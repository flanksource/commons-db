package sqlite

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/benbjohnson/litestream"
	"github.com/flanksource/commons/logger"

	"github.com/flanksource/commons-db/lease"
)

// replication is a running replica and the lease it runs under.
type replication struct {
	store *litestream.Store
	held  lease.Lease

	// closing makes the watcher return, and watched says that it did.
	closing chan struct{}
	watched chan struct{}
	lost    error
}

// acquire waits for the replica's lease.
func (r *Replica) acquire(ctx context.Context) (lease.Lease, error) {
	wait := r.LeaseWait
	if wait == 0 {
		wait = time.Minute
	}
	waiting, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	held, err := r.Lease.Lock(waiting)
	if err == nil {
		return held, nil
	}
	holders, holdersErr := r.Lease.Holders(ctx)
	return nil, errors.Join(fmt.Errorf("replica lease not acquired within %s, held by %v: %w", wait, holders, err), holdersErr)
}

// watch stops replicating at once when the lease is lost, without the final
// sync: another host may write the replica by then.
func (r *Replica) watch(running *replication, path string) {
	defer close(running.watched)
	select {
	case <-running.closing:
		return
	case <-running.held.Done():
	}
	running.lost = fmt.Errorf("sqlite record store %s: replication stopped: %w", path, running.held.Err())
	logger.Errorf("%v", running.lost)
	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	if err := running.store.Close(stopped); err != nil && !errors.Is(err, context.Canceled) {
		logger.Errorf("sqlite record store %s: stop replicating: %v", path, err)
	}
	if r.Lost != nil {
		r.Lost(running.lost)
	}
}

// close syncs what is left and releases the lease, or reports its loss.
func (r *replication) close() error {
	close(r.closing)
	<-r.watched
	err := r.lost
	if err == nil {
		err = r.store.Close(context.Background())
	}
	return errors.Join(err, r.held.Unlock(context.Background()))
}

// Replica replicates a backend's file with Litestream. Client builds the
// storage client, such as litestream/s3's or recordstore/litestreams3's, for
// name: the versioned file such as v6/records.db. Its path must include
// name, so each catalog version keeps its own copy.
type Replica struct {
	Client func(name string) (litestream.ReplicaClient, error)

	// Lease is held while this process replicates, so that two hosts never
	// write one replica: a mutex every host replicating to the same path shares,
	// such as one of lease/objectstore in the replica's own bucket. It is taken
	// before the file is restored, and a backend that cannot have it within
	// LeaseWait does not open.
	Lease lease.Lock
	// LeaseWait is how long to wait for the lease; zero is a minute. It should
	// exceed the lease's TTL, for the holder before may have crashed.
	LeaseWait time.Duration
	// Lost is called when the lease is lost while replicating. Replication has
	// stopped by then, and does not start again: what this process writes from
	// now on is only in its own file, so it should stop.
	Lost func(error)

	// SnapshotInterval is how often a full copy of the file is uploaded;
	// zero is Litestream's default of a day.
	SnapshotInterval time.Duration
	// SnapshotRetention is how long snapshots, and the changes after the
	// oldest one kept, stay in the replica: how far back a restore can go.
	// Zero is Litestream's default of a day.
	SnapshotRetention time.Duration
}

// restore fills path from the replica when path does not exist. An empty
// replica leaves path absent, for the backend to create.
func (r *Replica) restore(ctx context.Context, path string) error {
	db, err := r.db(path)
	if err != nil {
		return err
	}
	return db.EnsureExists(ctx)
}

// start replicates path under held until the replication is closed. Litestream
// runs the file's checkpoints from now on.
func (r *Replica) start(ctx context.Context, path string, held lease.Lease) (*replication, error) {
	db, err := r.db(path)
	if err != nil {
		return nil, err
	}
	store := litestream.NewStore([]*litestream.DB{db}, litestream.DefaultCompactionLevels)
	if r.SnapshotInterval > 0 {
		store.SnapshotInterval = r.SnapshotInterval
	}
	if r.SnapshotRetention > 0 {
		store.SnapshotRetention = r.SnapshotRetention
	}
	if err := store.Open(ctx); err != nil {
		return nil, errors.Join(err, store.Close(context.Background()))
	}
	// Litestream connects on its first sync, a second after Open, and Close
	// only syncs a connected file: a store closed sooner would lose its writes.
	if err := db.Sync(ctx); err != nil {
		return nil, errors.Join(err, store.Close(context.Background()))
	}
	running := &replication{store: store, held: held, closing: make(chan struct{}), watched: make(chan struct{})}
	go r.watch(running, path)
	return running, nil
}

// db is Litestream's handle on path, replicating to v<n>/<file>.
func (r *Replica) db(path string) (*litestream.DB, error) {
	client, err := r.Client(filepath.Base(filepath.Dir(path)) + "/" + filepath.Base(path))
	if err != nil {
		return nil, fmt.Errorf("replica client: %w", err)
	}
	db := litestream.NewDB(path)
	db.Replica = litestream.NewReplicaWithClient(db, client)
	return db, nil
}
