// Package replica replicates a record store's SQLite file with Litestream,
// inside the process that writes it.
//
// Litestream finds a replica client by the scheme of its URL, and a scheme is
// known once its client package is imported, so an application imports the
// storage it replicates to:
//
//	import _ "github.com/benbjohnson/litestream/s3"
//
//	replicator := replica.Litestream("s3://bucket/records", replica.Options{})
//	backend, err := sqlite.Open(sqlite.Options{Path: path, Replicator: replicator, ...})
package replica

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"time"

	"github.com/benbjohnson/litestream"
)

// LitestreamReplicator replicates one file to a Litestream replica URL. It
// implements recordstore/sqlite's Replicator.
type LitestreamReplicator struct {
	url     string
	options Options
	store   *litestream.Store
}

// Options tune how much history the replica keeps. A zero field keeps
// Litestream's default: a snapshot a day, kept for a day.
type Options struct {
	// SnapshotInterval is how often a full copy of the file is uploaded.
	SnapshotInterval time.Duration
	// SnapshotRetention is how long snapshots, and the changes after the
	// oldest one kept, stay in the replica: how far back a restore can go.
	SnapshotRetention time.Duration
}

// Litestream replicates under url: <dir>/v6/records.db goes to
// <url>/v6/records.db, so each catalog version keeps its own copy.
func Litestream(url string, options Options) *LitestreamReplicator {
	return &LitestreamReplicator{url: url, options: options}
}

// Restore restores path from its replica when path does not exist. A replica
// with nothing in it yet leaves path absent, for the backend to create.
func (r *LitestreamReplicator) Restore(ctx context.Context, path string) error {
	db, err := r.db(path)
	if err != nil {
		return err
	}
	return db.EnsureExists(ctx)
}

// Start replicates path until Stop. Litestream runs the file's checkpoints
// from now on.
func (r *LitestreamReplicator) Start(ctx context.Context, path string) error {
	if r.store != nil {
		return errors.New("litestream replicator already started")
	}
	db, err := r.db(path)
	if err != nil {
		return err
	}
	store := litestream.NewStore([]*litestream.DB{db}, litestream.DefaultCompactionLevels)
	if r.options.SnapshotInterval > 0 {
		store.SnapshotInterval = r.options.SnapshotInterval
	}
	if r.options.SnapshotRetention > 0 {
		store.SnapshotRetention = r.options.SnapshotRetention
	}
	if err := store.Open(ctx); err != nil {
		return errors.Join(fmt.Errorf("start litestream for %s: %w", path, err), store.Close(context.Background()))
	}
	// Litestream connects on its first sync, a second after Open, and Close
	// only syncs a connected file: a store closed sooner would lose its writes.
	if err := db.Sync(ctx); err != nil {
		return errors.Join(fmt.Errorf("start litestream for %s: %w", path, err), store.Close(context.Background()))
	}
	r.store = store
	return nil
}

// Stop syncs what the file holds to the replica and stops replicating.
func (r *LitestreamReplicator) Stop(ctx context.Context) error {
	if r.store == nil {
		return nil
	}
	err := r.store.Close(ctx)
	r.store = nil
	return err
}

// db is Litestream's handle on path, replicating to <url>/v<n>/<file>.
func (r *LitestreamReplicator) db(path string) (*litestream.DB, error) {
	base, err := url.Parse(r.url)
	if err != nil {
		return nil, fmt.Errorf("litestream replica url: %w", err)
	}
	name := base.JoinPath(filepath.Base(filepath.Dir(path)), filepath.Base(path))
	client, err := litestream.NewReplicaClientFromURL(name.String())
	if err != nil {
		return nil, fmt.Errorf("litestream replica %s: %w", r.url, err)
	}
	db := litestream.NewDB(path)
	db.Replica = litestream.NewReplicaWithClient(db, client)
	return db, nil
}
