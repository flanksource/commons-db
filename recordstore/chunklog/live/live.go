// Package live keeps a local sqlite copy of the rows a chunklog stream holds
// that are not yet compacted, so a realtime reader serves them without waiting
// for a compactor. Rows stay after compaction gives them a gseq until they age
// past LocalRetention; a row a tier dropped before it was sequenced is removed.
//
// The table Table holds one row per (kind, stream, node, seq): shipping a row
// twice stores it once, and compaction fills in its gseq in place.
package live

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/flanksource/commons-db/db/sqlitetable"
	"github.com/flanksource/commons-db/recordstore/chunklog"
	"github.com/flanksource/commons-db/sqlite"
)

// Table is the table holding the rows; its columns are kind, stream, node,
// seq, gseq (NULL until compacted), ts (sqlitetable.TimeLayout) and data
// (the row as JSON).
const Table = "live_rows"

const schema = `
CREATE TABLE IF NOT EXISTS live_rows (
	kind TEXT NOT NULL, stream TEXT NOT NULL, node TEXT NOT NULL, seq INTEGER NOT NULL,
	gseq INTEGER, ts TEXT NOT NULL, data TEXT NOT NULL,
	UNIQUE (kind, stream, node, seq)
);
CREATE TABLE IF NOT EXISTS live_watermarks (
	kind TEXT NOT NULL, stream TEXT NOT NULL, gseq INTEGER NOT NULL,
	PRIMARY KEY (kind, stream)
);`

// Options configure a live Store.
type Options struct {
	// Path is the sqlite file, created on first use.
	Path string
	// Reader reads the streams the store follows.
	Reader *chunklog.Reader
	// LocalRetention evicts rows that have a gseq and a writer time older than
	// this; zero keeps them.
	LocalRetention time.Duration
	// RetryFor is how long Run outlasts a store that fails; zero is
	// chunklog.DefaultRetryFor.
	RetryFor time.Duration
	Now      func() time.Time
}

// Store is the local db of a realtime reader.
type Store struct {
	options Options
	db      *sqlite.DB
}

// Open validates options and opens the db.
func Open(options Options) (*Store, error) {
	switch {
	case strings.TrimSpace(options.Path) == "":
		return nil, errors.New("chunklog live: a db path is required")
	case options.Reader == nil:
		return nil, errors.New("chunklog live: a reader is required")
	case options.LocalRetention < 0:
		return nil, errors.New("chunklog live: local retention cannot be negative")
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	db, err := sqlite.Open(sqlite.Options{Path: options.Path})
	if err != nil {
		return nil, err
	}
	err = db.Write(func(writer *sql.DB) error {
		_, err := writer.Exec(schema)
		return err
	})
	if err != nil {
		return nil, errors.Join(fmt.Errorf("chunklog live: create tables: %w", err), db.Close())
	}
	return &Store{options: options, db: db}, nil
}

// Path is the absolute path of the db file, for a reader that attaches it.
func (s *Store) Path() string { return s.db.Path() }

// DB is a query-only pool over the db.
func (s *Store) DB() *sql.DB { return s.db.Reader() }

// Close closes the db.
func (s *Store) Close() error { return s.db.Close() }

// Refresh brings ref up to date: compacted rows after the stream's watermark
// get their gseq (inserted when absent), the rows not yet compacted are
// inserted once, the uncompacted rows compaction has passed without giving a
// gseq (a tier dropped them) are removed, and rows with a gseq older than
// LocalRetention are evicted.
//
// Rows are stored in batches as they are read, so the db is not locked while
// the store is, and a refresh that fails goes on from where it got to.
func (s *Store) Refresh(ctx context.Context, ref chunklog.StreamRef) error {
	if err := s.refresh(ctx, ref); err != nil {
		return fmt.Errorf("chunklog live: refresh %s: %w", ref, err)
	}
	return nil
}

func (s *Store) refresh(ctx context.Context, ref chunklog.StreamRef) error {
	head, err := s.options.Reader.Head(ctx, ref)
	if err != nil {
		return err
	}
	after, err := s.resume(ctx, ref, head.FloorGseq)
	if err != nil {
		return err
	}
	w := rowWriter{store: s, ctx: ctx, ref: ref, watermark: after, cutoff: s.cutoff()}
	if err := s.options.Reader.ReadCommitted(ctx, ref, after, w.add); err != nil {
		return err
	}
	_, err = s.options.Reader.Read(ctx, ref, chunklog.Cursor{Gseq: head.LastGseq}, func(row chunklog.Row, _ *chunklog.Cursor) error {
		return w.add(row)
	})
	if err != nil {
		return err
	}
	w.watermark = max(w.watermark, head.LastGseq)
	return w.flush(func(tx *sql.Tx) error { return s.sweep(ctx, tx, ref, head) })
}

// write runs fn in a transaction.
func (s *Store) write(ctx context.Context, fn func(*sql.Tx) error) error {
	return s.db.Write(func(writer *sql.DB) error {
		tx, err := writer.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if err := fn(tx); err != nil {
			return errors.Join(err, tx.Rollback())
		}
		return tx.Commit()
	})
}

// resume is the gseq ref is stored up to. When rows after it expired before
// they were read, the copy starts over at the floor: the expired rows it holds
// are removed rather than left before a hole, and so are the uncompacted ones,
// whose fate expired with them. Those still uncompacted are read again.
func (s *Store) resume(ctx context.Context, ref chunklog.StreamRef, floor int64) (int64, error) {
	var after int64
	err := s.DB().QueryRowContext(ctx, `SELECT coalesce(max(gseq), 0) FROM live_watermarks WHERE kind = ? AND stream = ?`, ref.Kind, ref.Stream).Scan(&after)
	if err != nil || after >= floor {
		return after, err
	}
	return 0, s.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM live_rows WHERE kind = ? AND stream = ? AND (gseq IS NULL OR gseq <= ?)`, ref.Kind, ref.Stream, floor)
		return err
	})
}

// sweep removes the rows head says were dropped and those past retention.
func (s *Store) sweep(ctx context.Context, tx *sql.Tx, ref chunklog.StreamRef, head chunklog.Head) error {
	for node, seq := range head.Nodes {
		if _, err := tx.ExecContext(ctx, `DELETE FROM live_rows WHERE kind = ? AND stream = ? AND node = ? AND gseq IS NULL AND seq <= ?`, ref.Kind, ref.Stream, node, seq); err != nil {
			return err
		}
	}
	if s.options.LocalRetention == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM live_rows WHERE kind = ? AND stream = ? AND gseq IS NOT NULL AND ts < ?`, ref.Kind, ref.Stream, sqlitetable.FormatTime(s.cutoff()))
	return err
}

// cutoff is the writer time below which rows with a gseq are evicted, or the
// zero time when nothing is.
func (s *Store) cutoff() time.Time {
	if s.options.LocalRetention == 0 {
		return time.Time{}
	}
	return s.options.Now().Add(-s.options.LocalRetention)
}

const (
	batchRows  = 1000
	batchBytes = 4 << 20
)

// rowWriter stores the rows one refresh reads, a batch per transaction, each
// with the watermark of the rows stored so far.
type rowWriter struct {
	store     *Store
	ctx       context.Context
	ref       chunklog.StreamRef
	watermark int64
	cutoff    time.Time
	rows      []chunklog.Row
	bytes     int
}

func (w *rowWriter) add(row chunklog.Row) error {
	w.rows = append(w.rows, row)
	w.bytes += len(row.Data)
	w.watermark = max(w.watermark, row.Seq.Global)
	if len(w.rows) < batchRows && w.bytes < batchBytes {
		return nil
	}
	return w.flush(func(*sql.Tx) error { return nil })
}

// flush stores the rows added since the last one, then runs last, in one
// transaction.
func (w *rowWriter) flush(last func(*sql.Tx) error) error {
	err := w.store.write(w.ctx, func(tx *sql.Tx) error {
		for _, row := range w.rows {
			if err := w.write(tx, row); err != nil {
				return err
			}
		}
		if err := w.saveWatermark(tx); err != nil {
			return err
		}
		return last(tx)
	})
	w.rows, w.bytes = w.rows[:0], 0
	return err
}

// write upserts a compacted row, setting its gseq, and inserts a row not yet
// compacted unless the db holds it. A compacted row already past retention is
// not inserted: its uncompacted copy, if any, is removed by the head sweep.
func (w *rowWriter) write(tx *sql.Tx, row chunklog.Row) error {
	ts := sqlitetable.FormatTime(row.TS)
	if row.Seq.Global == 0 {
		_, err := tx.ExecContext(w.ctx, `INSERT INTO live_rows (kind, stream, node, seq, ts, data) VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
			w.ref.Kind, w.ref.Stream, row.Seq.Node, row.Seq.Local, ts, string(row.Data))
		return err
	}
	if row.TS.Before(w.cutoff) {
		return nil
	}
	_, err := tx.ExecContext(w.ctx, `INSERT INTO live_rows (kind, stream, node, seq, gseq, ts, data) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (kind, stream, node, seq) DO UPDATE SET gseq = excluded.gseq, ts = excluded.ts, data = excluded.data`,
		w.ref.Kind, w.ref.Stream, row.Seq.Node, row.Seq.Local, row.Seq.Global, ts, string(row.Data))
	return err
}

func (w *rowWriter) saveWatermark(tx *sql.Tx) error {
	_, err := tx.ExecContext(w.ctx, `INSERT INTO live_watermarks (kind, stream, gseq) VALUES (?, ?, ?)
		ON CONFLICT (kind, stream) DO UPDATE SET gseq = max(gseq, excluded.gseq)`, w.ref.Kind, w.ref.Stream, w.watermark)
	return err
}
