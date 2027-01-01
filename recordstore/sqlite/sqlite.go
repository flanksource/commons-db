// Package sqlite stores record streams in a SQLite file: a table per kind,
// keyed (stream_id, seq), with the kind's columns typed from its schema, and a
// record_streams table describing every stream.
//
// The same file is the query index a `sql` profile reads through ReadDSN, which
// is what makes a stream pageable, filterable and exportable by the native
// profile engine. Used as a durable backend it is the index already; behind
// another backend an Indexer keeps it caught up.
package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/flanksource/commons/logger"

	"github.com/flanksource/commons-db/db/sqlitetable"
	"github.com/flanksource/commons-db/lease"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/recordstore"
	sqlitedb "github.com/flanksource/commons-db/sqlite"
)

// Options configure a sqlite backend.
type Options struct {
	// Path is the database file as configured, <dir>/<file>. The backend opens
	// <dir>/v<catalog version>/<file>, so a build reading another catalog
	// version keeps its own file; see versionedFile. It must be a file rather
	// than memory: a profile reads it through a connection of its own.
	Path string

	// Schema resolves a kind to its columns, key and retention. A kind it
	// refuses cannot be written.
	Schema recordstore.SchemaResolver

	// TTL is how long a stream lives from its first append unless Expire moves
	// it, or how long a row of a kind retaining rows lives from its own append.
	// Zero keeps a stream until something expires it, and refuses a kind
	// retaining rows.
	TTL time.Duration

	// Derived marks the file as an index rebuilt from a source. A kind whose
	// columns changed since its table was created is then dropped with every
	// stream it held, for an Indexer to refill; in a durable file the same
	// change is an error, because those rows exist nowhere else.
	Derived bool

	// TrackIngestion persists counts of committed rows in minute buckets.
	TrackIngestion bool

	// Now is the clock streams are stamped and expired by. Nil is time.Now.
	Now func() time.Time

	// SweepInterval is how often the file removes the streams whose expiry
	// has passed, rows included, until it is closed. It is required: a stream
	// expires from a ttl or from the source an index mirrors, and a file that
	// never swept would keep every row it was ever given. A read-only backend
	// sweeps once promoted.
	SweepInterval time.Duration

	// ReadOnly opens the file another process writes, which must exist at
	// this build's catalog version, without writing it: no catalog creation,
	// no sweeper. Every mutation is handed to Submit as a batch, and a kind's
	// table is adopted from the catalog, or declared through Submit when the
	// file lacks it. A derived index cannot be read-only.
	ReadOnly bool

	// Submit hands a read-only backend's batches to the process writing the
	// file. Without it every mutation fails with sqlite.ErrReadOnly.
	Submit recordstore.Submitter

	// Replica replicates the file with Litestream while this process writes
	// it, and restores it when a writable open finds it missing. A derived
	// index cannot be replicated.
	Replica *Replica
}

// Backend is a recordstore.Backend over a SQLite file.
type Backend struct {
	database       *sqlitedb.DB
	schema         recordstore.SchemaResolver
	ttl            time.Duration
	derived        bool
	trackIngestion bool
	now            func() time.Time
	locks          recordstore.StreamLocks

	// stopSweeper cancels the sweeper goroutine and swept reports it gone.
	// lifecycle guards them against a Promote racing Close.
	lifecycle     sync.Mutex
	stopSweeper   context.CancelFunc
	swept         chan struct{}
	sweepInterval time.Duration
	closeOnce     sync.Once
	closeErr      error

	// readOnly is set while the backend submits its mutations rather than
	// writing them; submit is where they go.
	readOnly atomic.Bool
	submit   recordstore.Submitter

	// replica is the configured replica, and replicating its Litestream
	// store once this process writes the file; lifecycle guards it.
	replica     *Replica
	replicating *replication

	// walPending is set while a seal's WAL truncation waits on a reader.
	walPending atomic.Bool

	tablesMu sync.Mutex
	tables   map[string]kindTable
}

var (
	_ recordstore.Index        = (*Backend)(nil)
	_ recordstore.StreamLister = (*Backend)(nil)
)

// Open opens (creating when absent) the file at options.Path.
func Open(options Options) (*Backend, error) {
	if strings.TrimSpace(options.Path) == "" {
		return nil, fmt.Errorf("sqlite record store: a database path is required")
	}
	if options.Schema == nil {
		return nil, fmt.Errorf("sqlite record store: a schema resolver is required")
	}
	if options.TTL < 0 {
		return nil, fmt.Errorf("sqlite record store: stream ttl cannot be negative")
	}
	if options.SweepInterval <= 0 {
		return nil, fmt.Errorf("sqlite record store: a positive sweep interval is required, or expired streams are never removed")
	}
	if options.ReadOnly && options.Derived {
		return nil, fmt.Errorf("sqlite record store: a derived index is rebuilt by the process that owns it, so it cannot be opened read-only")
	}
	if options.Replica != nil && options.Derived {
		return nil, fmt.Errorf("sqlite record store: a derived index is rebuilt from its source, so it cannot be replicated")
	}
	if options.Replica != nil && options.Replica.Client == nil {
		return nil, fmt.Errorf("sqlite record store: a replica needs a client")
	}
	if options.Replica != nil && options.Replica.Lease == nil {
		return nil, fmt.Errorf("sqlite record store: a replica needs a lease, or two hosts could write it at once")
	}
	if options.Replica == nil || options.ReadOnly {
		return open(options, nil)
	}
	held, err := options.Replica.acquire(context.Background())
	if err != nil {
		return nil, fmt.Errorf("sqlite record store: %w", err)
	}
	backend, err := open(options, held)
	if err != nil {
		return nil, errors.Join(err, held.Unlock(context.Background()))
	}
	return backend, nil
}

// open opens the file, and restores and replicates it under held if that is
// not nil. It leaves held to the caller when it fails.
func open(options Options, held lease.Lease) (*Backend, error) {
	// Restored before openPath, so the restored file wins over copying an
	// older build's file in.
	if held != nil {
		configured, err := filepath.Abs(options.Path)
		if err != nil {
			return nil, fmt.Errorf("sqlite record store: resolve %s: %w", options.Path, err)
		}
		if err := options.Replica.restore(context.Background(), versionedPath(configured, catalogVersion)); err != nil {
			return nil, fmt.Errorf("sqlite record store: restore: %w", err)
		}
	}
	path, err := openPath(options)
	if err != nil {
		return nil, fmt.Errorf("sqlite record store: %w", err)
	}
	database, err := sqlitedb.Open(sqlitedb.Options{Path: path, ReadOnly: options.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("sqlite record store: %w", err)
	}
	now := options.Now
	if now == nil {
		now = time.Now
	}
	backend := &Backend{
		database: database, schema: options.Schema, ttl: options.TTL, derived: options.Derived,
		now: now, tables: map[string]kindTable{}, sweepInterval: options.SweepInterval, submit: options.Submit,
		trackIngestion: options.TrackIngestion && !options.Derived, replica: options.Replica,
	}
	if options.ReadOnly {
		backend.readOnly.Store(true)
		backend.stopSweeper, backend.swept = func() {}, make(chan struct{})
		close(backend.swept)
		if _, err := inspectCatalog(context.Background(), database.Reader(), path, catalogVersion); err != nil {
			return nil, errors.Join(fmt.Errorf("sqlite record store %s: %w", path, err), database.Close())
		}
		return backend, nil
	}
	if err := backend.createCatalog(context.Background()); err != nil {
		return nil, errors.Join(err, database.Close())
	}
	if err := backend.optimize(context.Background()); err != nil {
		return nil, errors.Join(err, database.Close())
	}
	if held != nil {
		if err := backend.startReplicating(context.Background(), held); err != nil {
			return nil, errors.Join(err, database.Close())
		}
	}
	backend.startSweeper(options.SweepInterval)
	return backend, nil
}

// startReplicating starts the replica under held, once this process writes the
// file.
func (b *Backend) startReplicating(ctx context.Context, held lease.Lease) error {
	running, err := b.replica.start(ctx, b.Path(), held)
	if err != nil {
		return fmt.Errorf("sqlite record store %s: start replicating: %w", b.Path(), err)
	}
	b.replicating = running
	return nil
}

// promoteReplica takes the replica's lease and starts replicating, if a replica
// is configured.
func (b *Backend) promoteReplica(ctx context.Context) error {
	if b.replica == nil {
		return nil
	}
	held, err := b.replica.acquire(ctx)
	if err != nil {
		return fmt.Errorf("sqlite record store %s: %w", b.Path(), err)
	}
	if err := b.startReplicating(ctx, held); err != nil {
		return errors.Join(err, held.Unlock(context.WithoutCancel(ctx)))
	}
	return nil
}

// openPath is the versioned file options open. A writer resolves it, copying
// a predecessor in; a read-only backend takes the file the writer resolved.
func openPath(options Options) (string, error) {
	if !options.ReadOnly {
		return versionedFile(context.Background(), options.Path, options.Derived)
	}
	configured, err := filepath.Abs(options.Path)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", options.Path, err)
	}
	return versionedPath(configured, catalogVersion), nil
}

// startSweeper sweeps the file every interval until Close. A sweep that fails
// is logged and retried on the next tick: there is no caller to hand the error
// to, and giving up would stop removing expired streams for good.
func (b *Backend) startSweeper(interval time.Duration) {
	ctx, cancel := context.WithCancel(context.Background())
	b.stopSweeper, b.swept = cancel, make(chan struct{})
	replicating := b.replicating
	go func() {
		defer close(b.swept)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if _, err := b.Sweep(ctx); err != nil && ctx.Err() == nil {
					logger.Errorf("sqlite record store %s: sweep: %v", b.Path(), err)
				}
				if _, err := b.Compact(ctx); err != nil && ctx.Err() == nil {
					logger.Errorf("sqlite record store %s: compact: %v", b.Path(), err)
				}
				if err := b.optimize(ctx); err != nil && ctx.Err() == nil {
					logger.Errorf("%v", err)
				}
				if err := b.retryWAL(ctx, replicating); err != nil && ctx.Err() == nil {
					logger.Errorf("%v", err)
				}
			}
		}
	}()
}

// ReadDSN is the read-only DSN a profile connection reads the file through.
func (b *Backend) ReadDSN() string {
	return b.database.ReadDSN()
}

// Path is the database file.
func (b *Backend) Path() string { return b.database.Path() }

// Lease holds off every row and schema mutation until the returned function is
// called, so an external reader can issue multiple stable paging statements.
func (b *Backend) Lease() func() {
	return b.database.Lease()
}

// Append numbers the rows it keeps after the stream's high seq.
func (b *Backend) Append(ctx context.Context, stream, kind string, rows []recordstore.Row) (recordstore.AppendResult, error) {
	if err := recordstore.ValidateAppend(stream, kind); err != nil {
		return recordstore.AppendResult{}, err
	}
	if b.readOnly.Load() {
		return b.submitAppend(ctx, stream, kind, rows)
	}
	unlock := b.locks.Lock(stream)
	defer unlock()
	if err := b.purgeExpired(ctx, stream); err != nil {
		return recordstore.AppendResult{}, err
	}
	// The stream's own kind is checked before the new kind is resolved, so a
	// write under the wrong kind says so rather than that the kind is unknown.
	if existing, err := b.Meta(ctx, stream); err == nil && existing.Kind != kind {
		return recordstore.AppendResult{}, fmt.Errorf("stream %q holds kind %q, not %q", stream, existing.Kind, kind)
	}
	table, err := b.kindTable(kind)
	if err != nil {
		return recordstore.AppendResult{}, err
	}
	table, write, err := b.planAppend(ctx, table, stream, rows)
	if err != nil {
		return recordstore.AppendResult{}, err
	}
	var result recordstore.AppendResult
	err = b.database.Write(func(writer *sql.DB) error {
		return inTx(ctx, writer, fmt.Sprintf("stream %q", stream), func(tx *sql.Tx) error {
			var err error
			result, err = b.appendTx(ctx, tx, table, stream, write, b.now())
			return err
		})
	})
	return result, err
}

// appendWrite is an append checked against its kind before any transaction
// begins: the rows as the table stores them, their keys and the retention the
// write applies.
type appendWrite struct {
	stored    []query.Row
	keys      []string
	retention time.Duration
}

// planAppend checks rows against table and converts them, returning the
// table they are stored in: a dynamic kind's, widened with their new columns.
func (b *Backend) planAppend(ctx context.Context, table kindTable, stream string, rows []recordstore.Row) (kindTable, appendWrite, error) {
	retention, err := table.schema.RetentionTTL(b.ttl)
	if err != nil {
		return kindTable{}, appendWrite{}, fmt.Errorf("stream %q: %w", stream, err)
	}
	keys, err := table.schema.RowKeys(rows)
	if err != nil {
		return kindTable{}, appendWrite{}, fmt.Errorf("stream %q: %w", stream, err)
	}
	table, stored, err := b.rowsFor(ctx, table, rows)
	if err != nil {
		return kindTable{}, appendWrite{}, fmt.Errorf("stream %q: %w", stream, err)
	}
	return table, appendWrite{stored: stored, keys: keys, retention: retention}, nil
}

// inTx runs fn in one transaction on writer and commits it; what names the
// work in the begin and commit errors.
func inTx(ctx context.Context, writer *sql.DB, what string, fn func(*sql.Tx) error) error {
	tx, err := writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("%s: begin: %w", what, err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("%s: commit: %w", what, err)
	}
	return nil
}

// appendTx trims what the kind's retention has let go, skips the rows whose
// keys the stream still holds — or, for a kind that replaces stored rows,
// removes the stored rows under those keys — and numbers the rows it keeps
// after the high seq, writing them with the stream's metadata in tx. The
// caller holds the stream's lock.
func (b *Backend) appendTx(ctx context.Context, tx *sql.Tx, table kindTable, stream string, write appendWrite, now time.Time) (recordstore.AppendResult, error) {
	meta, err := b.openStream(ctx, tx, stream, table.schema.Kind, now)
	if err != nil {
		return recordstore.AppendResult{}, err
	}
	if write.retention > 0 {
		if meta, err = trimTx(ctx, tx, table.Table, meta, now.Add(-write.retention)); err != nil {
			return recordstore.AppendResult{}, err
		}
		expires := now.Add(write.retention)
		meta.ExpiresAt = &expires
	}
	var result recordstore.AppendResult
	stored := write.stored
	if table.schema.Options.OnConflict == recordstore.OnConflictReplace {
		result.Replaced, err = replaceStoredRows(ctx, tx, table, stream, write.keys)
	} else {
		stored, result.Skipped, err = unstoredRows(ctx, tx, table, stream, write)
	}
	if err != nil {
		return recordstore.AppendResult{}, err
	}
	result.Window = recordstore.Window{From: meta.HighSeq + 1, To: meta.HighSeq + int64(len(stored))}
	if err := insertRows(ctx, tx, table, stream, windowSeqs(result.Window), stored, now); err != nil {
		return recordstore.AppendResult{}, err
	}
	meta.Total += int64(len(stored)) - result.Replaced
	meta.HighSeq, meta.UpdatedAt = result.Window.To, now
	if err := upsertMeta(ctx, tx, meta); err != nil {
		return recordstore.AppendResult{}, err
	}
	if b.trackIngestion && len(stored) > 0 {
		if err := recordActivity(ctx, tx, now, int64(len(stored))); err != nil {
			return recordstore.AppendResult{}, fmt.Errorf("record ingestion for stream %q: %w", stream, err)
		}
	}
	return result, nil
}

// purgeExpired removes an expired stream nothing has swept yet, so a write
// starts it again at seq 1 rather than colliding with rows that still hold
// those seqs. It holds the write lock throughout, so no leased read loses its
// rows part way.
func (b *Backend) purgeExpired(ctx context.Context, stream string) error {
	return b.database.Write(func(writer *sql.DB) error {
		var kind string
		err := writer.QueryRowContext(ctx, `SELECT kind FROM record_streams
			WHERE stream_id = ? AND expires_at IS NOT NULL AND expires_at <= ?`, stream, sqlitetable.FormatTime(b.now())).Scan(&kind)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("stream %q: read expiry: %w", stream, err)
		}
		return b.removeStream(ctx, writer, stream, kind)
	})
}

// openStream reads stream for a write, or starts it under kind.
func (b *Backend) openStream(ctx context.Context, tx *sql.Tx, stream, kind string, now time.Time) (recordstore.Meta, error) {
	meta, err := b.openStoredStream(ctx, tx, stream, now)
	if errors.Is(err, recordstore.ErrNotFound) {
		meta = recordstore.NewStreamMeta(stream, kind, now)
		if b.ttl > 0 {
			expires := now.Add(b.ttl)
			meta.ExpiresAt = &expires
		}
		return meta, nil
	}
	if err != nil {
		return recordstore.Meta{}, err
	}
	if meta.Kind != kind {
		return recordstore.Meta{}, invalidEntry{fmt.Errorf("stream %q holds kind %q, not %q", stream, meta.Kind, kind)}
	}
	return meta, recordstore.RefuseSealed(meta)
}

// openStoredStream removes an expired incarnation in the caller's write
// transaction before a replacement starts at seq 1.
func (b *Backend) openStoredStream(ctx context.Context, tx *sql.Tx, stream string, now time.Time) (recordstore.Meta, error) {
	meta, err := loadMeta(ctx, tx, stream)
	if err != nil || !meta.Expired(now) {
		return meta, err
	}
	if err := removeStreamTx(ctx, tx, stream, meta.Kind); err != nil {
		return recordstore.Meta{}, err
	}
	return recordstore.Meta{}, fmt.Errorf("stream %q expired at %s: %w", stream, meta.ExpiresAt, recordstore.ErrNotFound)
}

// Meta describes stream.
func (b *Backend) Meta(ctx context.Context, stream string) (recordstore.Meta, error) {
	if err := recordstore.ValidateStream(stream); err != nil {
		return recordstore.Meta{}, err
	}
	return readMeta(ctx, b.database.Reader(), stream, b.now())
}

// Streams describes every stream that has not expired.
func (b *Backend) Streams(ctx context.Context) ([]recordstore.Meta, error) {
	now := b.now()
	rows, err := b.database.Reader().QueryContext(ctx, selectMeta+` WHERE expires_at IS NULL OR expires_at > ? ORDER BY stream_id`, sqlitetable.FormatTime(now))
	if err != nil {
		return nil, fmt.Errorf("sqlite record store %s: list streams: %w", b.Path(), err)
	}
	defer func() { _ = rows.Close() }()
	var metas []recordstore.Meta
	for rows.Next() {
		meta, err := scanMeta("listed", rows.Scan)
		if err != nil {
			return nil, err
		}
		metas = append(metas, meta)
	}
	return metas, rows.Err()
}

// Expire moves stream's expiry to ttl from now.
func (b *Backend) Expire(ctx context.Context, stream string, ttl time.Duration) error {
	if err := recordstore.ValidateTTL(ttl); err != nil {
		return err
	}
	if err := recordstore.ValidateStream(stream); err != nil {
		return err
	}
	if b.readOnly.Load() {
		_, err := b.submitEntry(ctx, recordstore.BatchEntry{Op: recordstore.BatchExpire, Stream: stream, TTL: ttl})
		return err
	}
	return b.database.Write(func(writer *sql.DB) error {
		return inTx(ctx, writer, fmt.Sprintf("stream %q: expire", stream), func(tx *sql.Tx) error {
			return expireTx(ctx, tx, stream, ttl, b.now())
		})
	})
}

// expireTx moves stream's expiry to ttl from now in tx.
func expireTx(ctx context.Context, tx *sql.Tx, stream string, ttl time.Duration, now time.Time) error {
	result, err := tx.ExecContext(ctx,
		`UPDATE record_streams SET expires_at = ? WHERE stream_id = ? AND (expires_at IS NULL OR expires_at > ?)`,
		sqlitetable.FormatTime(now.Add(ttl)), stream, sqlitetable.FormatTime(now))
	if err != nil {
		return fmt.Errorf("stream %q: expire: %w", stream, err)
	}
	if affected, err := result.RowsAffected(); err != nil || affected == 0 {
		return errors.Join(fmt.Errorf("stream %q: %w", stream, recordstore.ErrNotFound), err)
	}
	return nil
}

// Seal marks stream complete on its record_streams row, then truncates the WAL
// (sealWAL), so the sealed rows are in the file itself. Sealing a sealed
// stream truncates again. An index mirrors a sealed source through it once it
// holds every row the source does.
func (b *Backend) Seal(ctx context.Context, stream string) error {
	if err := recordstore.ValidateStream(stream); err != nil {
		return err
	}
	if b.readOnly.Load() {
		_, err := b.submitEntry(ctx, recordstore.BatchEntry{Op: recordstore.BatchSeal, Stream: stream})
		return err
	}
	unlock := b.locks.Lock(stream)
	defer unlock()
	err := b.database.Write(func(writer *sql.DB) error {
		return inTx(ctx, writer, fmt.Sprintf("stream %q: seal", stream), func(tx *sql.Tx) error {
			return sealTx(ctx, tx, stream, b.now())
		})
	})
	if err != nil {
		return err
	}
	return b.sealWAL(ctx)
}

// sealTx marks stream complete in tx. The caller holds the stream's lock.
func sealTx(ctx context.Context, tx *sql.Tx, stream string, now time.Time) error {
	result, err := tx.ExecContext(ctx,
		`UPDATE record_streams SET sealed = 1, updated_at = CASE WHEN sealed = 1 THEN updated_at ELSE ? END
			WHERE stream_id = ? AND (expires_at IS NULL OR expires_at > ?)`,
		sqlitetable.FormatTime(now), stream, sqlitetable.FormatTime(now))
	if err != nil {
		return fmt.Errorf("stream %q: seal: %w", stream, err)
	}
	if affected, err := result.RowsAffected(); err != nil || affected == 0 {
		return errors.Join(fmt.Errorf("stream %q: %w", stream, recordstore.ErrNotFound), err)
	}
	return nil
}

func (b *Backend) Reopen(ctx context.Context, stream, generation string) error {
	if err := recordstore.ValidateStream(stream); err != nil {
		return err
	}
	if generation == "" {
		return fmt.Errorf("stream %q: reopen requires a generation", stream)
	}
	if b.readOnly.Load() {
		_, err := b.submitEntry(ctx, recordstore.BatchEntry{Op: recordstore.BatchReopen, Stream: stream, Generation: generation})
		return err
	}
	unlock := b.locks.Lock(stream)
	defer unlock()
	return b.database.Write(func(writer *sql.DB) error {
		return inTx(ctx, writer, fmt.Sprintf("stream %q: reopen", stream), func(tx *sql.Tx) error {
			return reopenTx(ctx, tx, stream, generation, b.now())
		})
	})
}

// reopenTx resumes stream's sealed generation in tx. The caller holds the
// stream's lock.
func reopenTx(ctx context.Context, tx *sql.Tx, stream, generation string, now time.Time) error {
	result, err := tx.ExecContext(ctx,
		`UPDATE record_streams SET sealed = 0, updated_at = ? WHERE stream_id = ? AND generation = ? AND sealed = 1 AND (expires_at IS NULL OR expires_at > ?)`,
		sqlitetable.FormatTime(now), stream, generation, sqlitetable.FormatTime(now))
	if err != nil {
		return fmt.Errorf("stream %q: reopen: %w", stream, err)
	}
	if affected, err := result.RowsAffected(); err != nil || affected != 1 {
		return errors.Join(fmt.Errorf("stream %q: sealed generation %q was not found: %w", stream, generation, recordstore.ErrNotFound), err)
	}
	return nil
}

// SetExpiry makes an index expire at the source's exact deadline. A nil
// deadline keeps it for as long as its source exists.
func (b *Backend) SetExpiry(ctx context.Context, stream string, expiresAt *time.Time) error {
	if err := recordstore.ValidateStream(stream); err != nil {
		return err
	}
	var value any
	if expiresAt != nil {
		value = sqlitetable.FormatTime(*expiresAt)
	}
	return b.database.Write(func(writer *sql.DB) error {
		result, err := writer.ExecContext(ctx, `UPDATE record_streams SET expires_at = ? WHERE stream_id = ?`, value, stream)
		if err != nil {
			return fmt.Errorf("stream %q: set index expiry: %w", stream, err)
		}
		if affected, err := result.RowsAffected(); err != nil || affected == 0 {
			return errors.Join(fmt.Errorf("stream %q: %w", stream, recordstore.ErrNotFound), err)
		}
		return nil
	})
}

// Close stops the sweeper, waiting out a sweep in progress, and closes the
// file.
func (b *Backend) Close() error {
	b.closeOnce.Do(func() {
		b.lifecycle.Lock()
		defer b.lifecycle.Unlock()
		b.stopSweeper()
		<-b.swept
		b.closeErr = b.database.Close()
		// Stopped after our connections close, so its last sync has every write.
		if b.replicating != nil {
			b.closeErr = errors.Join(b.closeErr, b.replicating.close())
		}
	})
	return b.closeErr
}
