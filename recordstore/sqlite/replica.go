package sqlite

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/benbjohnson/litestream"
)

// Replica replicates a backend's file with Litestream. Client builds the
// storage client, such as litestream/s3's or recordstore/litestreams3's, for
// name: the versioned file such as v6/records.db. Its path must include
// name, so each catalog version keeps its own copy.
type Replica struct {
	Client func(name string) (litestream.ReplicaClient, error)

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

// start replicates path until the returned store is closed. Litestream runs
// the file's checkpoints from now on.
func (r *Replica) start(ctx context.Context, path string) (*litestream.Store, error) {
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
	return store, nil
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
