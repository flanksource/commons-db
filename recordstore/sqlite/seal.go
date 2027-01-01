package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/benbjohnson/litestream"
	"github.com/flanksource/commons/logger"

	"github.com/flanksource/commons-db/recordstore"
)

// errWALBusy reports a WAL truncation a reader holding an older snapshot kept
// from finishing.
var errWALBusy = errors.New("a reader holds an older snapshot of the WAL")

// sealWAL truncates the WAL after a seal. A reader holding an older snapshot
// — a tail waiting inside a scan — keeps it from finishing; that is no reason
// to fail the seal, which has committed, so the truncation is left pending and
// retried on the sweeper's next tick (retryWAL). SQLite also removes the WAL
// when the file's last connection closes.
func (b *Backend) sealWAL(ctx context.Context) error {
	b.lifecycle.Lock()
	replicating := b.replicating
	b.lifecycle.Unlock()
	err := b.truncateWAL(ctx, replicating)
	if errors.Is(err, errWALBusy) {
		b.walPending.Store(true)
		logger.Debugf("%v; retrying on the next sweep", err)
		return nil
	}
	return err
}

// retryWAL retries a truncation a reader kept a seal from finishing. The
// sweeper calls it with the replica it started under, as Close holds the
// lifecycle lock while it waits the sweeper out.
func (b *Backend) retryWAL(ctx context.Context, replicating *replication) error {
	if !b.walPending.Load() {
		return nil
	}
	err := b.truncateWAL(ctx, replicating)
	if errors.Is(err, errWALBusy) {
		return nil
	}
	if err == nil {
		b.walPending.Store(false)
	}
	return err
}

// truncateWAL moves every committed page of the WAL into the file and cuts
// the WAL back, so a sealed stream's rows sit in the file a copy, an archive
// or a reader of the file alone sees. A replicated file is checkpointed
// through Litestream, which first ships the WAL's frames to the replica: the
// replica stays continuous, and its next write starts a fresh, near-empty WAL;
// Litestream owns that file's checkpoints, and finishes one a reader blocked
// on its own schedule. A derived index is rebuilt from its source, and is
// left alone.
func (b *Backend) truncateWAL(ctx context.Context, replicating *replication) error {
	if b.derived {
		return nil
	}
	if replicating != nil && replicating.held.Err() == nil {
		databases := replicating.store.DBs()
		if len(databases) != 1 {
			return fmt.Errorf("sqlite record store %s: truncate WAL: the replica holds %d files, not this one", b.Path(), len(databases))
		}
		if err := databases[0].Checkpoint(ctx, litestream.CheckpointModeTruncate); err != nil {
			return fmt.Errorf("sqlite record store %s: truncate WAL through the replica: %w", b.Path(), err)
		}
		return nil
	}
	return b.database.Write(func(writer *sql.DB) error {
		var busy, walPages, moved int
		if err := writer.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &walPages, &moved); err != nil {
			return fmt.Errorf("sqlite record store %s: truncate WAL: %w", b.Path(), err)
		}
		if busy != 0 {
			return fmt.Errorf("sqlite record store %s: truncate WAL: %d of %d pages moved: %w", b.Path(), moved, walPages, errWALBusy)
		}
		return nil
	})
}

// sealsIn reports whether a batch sealed a stream: an entry sealing one, or
// an append sealing its stream, that succeeded.
func sealsIn(entries []recordstore.BatchEntry, result recordstore.BatchResult) bool {
	for index, entry := range entries {
		if (entry.Op == recordstore.BatchSeal || entry.Seal) && index < len(result.Entries) && result.Entries[index].Error == nil {
			return true
		}
	}
	return false
}
