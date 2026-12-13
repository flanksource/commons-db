// Package duckdb stores record streams in a DuckDB file: every stream's rows
// in one record_rows table as JSON text, keyed (stream_id, seq), with a
// record_streams table describing every stream and record_appends recording
// when each append was made, so any kind is stored without per-kind DDL.
//
// DuckDB is single-writer per process, so the backend serializes every write
// behind one mutex and runs each in a transaction; reads share the pool.
package duckdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	_ "github.com/duckdb/duckdb-go/v2"
	"github.com/flanksource/commons/logger"

	"github.com/flanksource/commons-db/recordstore"
)

// Options configure a duckdb backend.
type Options struct {
	// Path is the database file. It must be a file rather than memory, so a
	// reopened backend sees every stream written before.
	Path string

	// Schema resolves a kind to its key, retention and conflict handling. A
	// kind it refuses cannot be written.
	Schema recordstore.SchemaResolver

	// TTL is how long a stream lives from its first append unless Expire moves
	// it, or how long a row of a kind retaining rows lives from its own append.
	// Zero keeps a stream until something expires it, and refuses a kind
	// retaining rows.
	TTL time.Duration

	// Now is the clock streams are stamped and expired by. Nil is time.Now.
	Now func() time.Time

	// SweepInterval is how often the file removes the streams whose expiry has
	// passed, rows included, until it is closed. It is required, or expired
	// streams would never leave the file.
	SweepInterval time.Duration
}

// Backend is a recordstore.Backend over a DuckDB file.
type Backend struct {
	db     *sql.DB
	path   string
	schema recordstore.SchemaResolver
	ttl    time.Duration
	now    func() time.Time

	writeMu sync.Mutex

	stopSweeper context.CancelFunc
	swept       chan struct{}
	closeOnce   sync.Once
	closeErr    error
}

var (
	_ recordstore.Backend  = (*Backend)(nil)
	_ recordstore.Reopener = (*Backend)(nil)
)

var catalog = []string{
	`CREATE TABLE IF NOT EXISTS record_streams (
		stream_id VARCHAR NOT NULL, kind VARCHAR NOT NULL, generation VARCHAR NOT NULL,
		total BIGINT NOT NULL, low_seq BIGINT NOT NULL, high_seq BIGINT NOT NULL,
		updated_at BIGINT NOT NULL, expires_at BIGINT,
		sealed BOOLEAN NOT NULL, capped BOOLEAN NOT NULL, compactions BIGINT NOT NULL)`,
	`CREATE TABLE IF NOT EXISTS record_rows (
		stream_id VARCHAR NOT NULL, seq BIGINT NOT NULL, row_key VARCHAR, row_json VARCHAR NOT NULL)`,
	`CREATE TABLE IF NOT EXISTS record_appends (
		stream_id VARCHAR NOT NULL, last_seq BIGINT NOT NULL, appended_at BIGINT NOT NULL)`,
}

// Open opens (creating when absent) the file at options.Path.
func Open(options Options) (*Backend, error) {
	if strings.TrimSpace(options.Path) == "" {
		return nil, fmt.Errorf("duckdb record store: a database path is required")
	}
	if options.Schema == nil {
		return nil, fmt.Errorf("duckdb record store: a schema resolver is required")
	}
	if options.TTL < 0 {
		return nil, fmt.Errorf("duckdb record store: stream ttl cannot be negative")
	}
	if options.SweepInterval <= 0 {
		return nil, fmt.Errorf("duckdb record store: a positive sweep interval is required, or expired streams are never removed")
	}
	db, err := sql.Open("duckdb", options.Path)
	if err != nil {
		return nil, fmt.Errorf("duckdb record store %s: open: %w", options.Path, err)
	}
	for _, statement := range catalog {
		if _, err := db.ExecContext(context.Background(), statement); err != nil {
			return nil, errors.Join(fmt.Errorf("duckdb record store %s: create catalog: %w", options.Path, err), db.Close())
		}
	}
	now := options.Now
	if now == nil {
		now = time.Now
	}
	backend := &Backend{db: db, path: options.Path, schema: options.Schema, ttl: options.TTL, now: now}
	backend.startSweeper(options.SweepInterval)
	return backend, nil
}

// Path is the database file.
func (b *Backend) Path() string { return b.path }

// startSweeper sweeps the file every interval until Close. A failed sweep is
// logged and retried on the next tick: there is no caller to hand it to.
func (b *Backend) startSweeper(interval time.Duration) {
	ctx, cancel := context.WithCancel(context.Background())
	b.stopSweeper, b.swept = cancel, make(chan struct{})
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
					logger.Errorf("duckdb record store %s: sweep: %v", b.path, err)
				}
			}
		}
	}()
}

// Sweep removes every stream whose expiry has passed, rows included, and
// returns how many it removed.
func (b *Backend) Sweep(ctx context.Context) (int, error) {
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	var count int
	err := inTx(ctx, b.db, "sweep "+b.path, func(tx *sql.Tx) error {
		expired, err := expiredStreams(ctx, tx, b.now())
		if err != nil {
			return err
		}
		for _, stream := range expired {
			if err := removeStream(ctx, tx, stream); err != nil {
				return err
			}
		}
		count = len(expired)
		return nil
	})
	return count, err
}

func expiredStreams(ctx context.Context, tx *sql.Tx, now time.Time) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT stream_id FROM record_streams WHERE expires_at IS NOT NULL AND expires_at <= ?`, now.UnixNano())
	if err != nil {
		return nil, fmt.Errorf("list expired streams: %w", err)
	}
	var expired []string
	for rows.Next() {
		var stream string
		if err := rows.Scan(&stream); err != nil {
			return nil, errors.Join(fmt.Errorf("list expired streams: %w", err), rows.Close())
		}
		expired = append(expired, stream)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, fmt.Errorf("list expired streams: %w", err)
	}
	return expired, nil
}

// Close stops the sweeper, waiting out a sweep in progress, and closes the
// file.
func (b *Backend) Close() error {
	b.closeOnce.Do(func() {
		b.stopSweeper()
		<-b.swept
		b.closeErr = b.db.Close()
	})
	return b.closeErr
}

// inTx runs fn in one transaction on db and commits it; what names the work in
// the begin and commit errors.
func inTx(ctx context.Context, db *sql.DB, what string, fn func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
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
