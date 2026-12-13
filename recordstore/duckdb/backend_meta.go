package duckdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/flanksource/commons-db/recordstore"
)

// scanPage is how many rows Scan reads per query. Each page is read whole
// before fn sees it, so a slow callback never holds a connection open.
const scanPage = 512

type queryer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Meta describes stream.
func (b *Backend) Meta(ctx context.Context, stream string) (recordstore.Meta, error) {
	if err := recordstore.ValidateStream(stream); err != nil {
		return recordstore.Meta{}, err
	}
	return liveMeta(ctx, b.db, stream, b.now())
}

// liveMeta is stream's metadata, or ErrNotFound once its expiry has passed.
func liveMeta(ctx context.Context, db queryer, stream string, now time.Time) (recordstore.Meta, error) {
	meta, err := loadMeta(ctx, db, stream)
	if err != nil {
		return recordstore.Meta{}, err
	}
	if meta.Expired(now) {
		return recordstore.Meta{}, fmt.Errorf("stream %q expired at %s: %w", stream, meta.ExpiresAt, recordstore.ErrNotFound)
	}
	return meta, nil
}

// loadMeta is stream's stored metadata, expired or not.
func loadMeta(ctx context.Context, db queryer, stream string) (recordstore.Meta, error) {
	meta := recordstore.Meta{Stream: stream}
	var updated int64
	var expires sql.NullInt64
	err := db.QueryRowContext(ctx,
		`SELECT generation, kind, total, low_seq, high_seq, updated_at, expires_at, capped, sealed, compactions
			FROM record_streams WHERE stream_id = ?`, stream).
		Scan(&meta.Generation, &meta.Kind, &meta.Total, &meta.LowSeq, &meta.HighSeq, &updated, &expires, &meta.Capped, &meta.Sealed, &meta.Compactions)
	if errors.Is(err, sql.ErrNoRows) {
		return recordstore.Meta{}, fmt.Errorf("stream %q: %w", stream, recordstore.ErrNotFound)
	}
	if err != nil {
		return recordstore.Meta{}, fmt.Errorf("stream %q: read meta: %w", stream, err)
	}
	meta.UpdatedAt = time.Unix(0, updated)
	if expires.Valid {
		at := time.Unix(0, expires.Int64)
		meta.ExpiresAt = &at
	}
	if err := meta.Validate(); err != nil {
		return recordstore.Meta{}, fmt.Errorf("stream %q: invalid metadata: %w", stream, err)
	}
	return meta, nil
}

// upsertMeta writes meta as its stream's only record_streams row.
func upsertMeta(ctx context.Context, tx *sql.Tx, meta recordstore.Meta) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM record_streams WHERE stream_id = ?`, meta.Stream); err != nil {
		return fmt.Errorf("stream %q: replace meta: %w", meta.Stream, err)
	}
	var expires any
	if meta.ExpiresAt != nil {
		expires = meta.ExpiresAt.UnixNano()
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO record_streams
		(stream_id, kind, generation, total, low_seq, high_seq, updated_at, expires_at, sealed, capped, compactions)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		meta.Stream, meta.Kind, meta.Generation, meta.Total, meta.LowSeq, meta.HighSeq,
		meta.UpdatedAt.UnixNano(), expires, meta.Sealed, meta.Capped, meta.Compactions)
	if err != nil {
		return fmt.Errorf("stream %q: write meta: %w", meta.Stream, err)
	}
	return nil
}

// removeStream removes, in tx, stream's rows, append times and metadata.
func removeStream(ctx context.Context, tx *sql.Tx, stream string) error {
	for _, table := range []string{"record_rows", "record_appends", "record_streams"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE stream_id = ?`, stream); err != nil {
			return fmt.Errorf("stream %q: remove from %s: %w", stream, table, err)
		}
	}
	return nil
}

// storedRow is one row as record_rows holds it.
type storedRow struct {
	seq     int64
	encoded string
}

// Scan calls fn with every row after afterSeq, in seq order, a page at a time.
func (b *Backend) Scan(ctx context.Context, stream string, afterSeq int64, fn func(int64, recordstore.Row) error) error {
	if _, err := b.Meta(ctx, stream); err != nil {
		return err
	}
	for {
		page, err := b.scanPage(ctx, stream, afterSeq)
		if err != nil {
			return err
		}
		for _, stored := range page {
			row, err := recordstore.DecodeRow([]byte(stored.encoded))
			if err != nil {
				return fmt.Errorf("stream %q seq %d: %w", stream, stored.seq, err)
			}
			if err := fn(stored.seq, row); err != nil {
				return err
			}
			afterSeq = stored.seq
		}
		if len(page) < scanPage {
			return nil
		}
	}
}

func (b *Backend) scanPage(ctx context.Context, stream string, afterSeq int64) ([]storedRow, error) {
	rows, err := b.db.QueryContext(ctx,
		`SELECT seq, row_json FROM record_rows WHERE stream_id = ? AND seq > ? ORDER BY seq LIMIT ?`, stream, afterSeq, scanPage)
	if err != nil {
		return nil, fmt.Errorf("stream %q: scan after seq %d: %w", stream, afterSeq, err)
	}
	page := make([]storedRow, 0, scanPage)
	for rows.Next() {
		var stored storedRow
		if err := rows.Scan(&stored.seq, &stored.encoded); err != nil {
			return nil, errors.Join(fmt.Errorf("stream %q: scan after seq %d: %w", stream, afterSeq, err), rows.Close())
		}
		page = append(page, stored)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, fmt.Errorf("stream %q: scan after seq %d: %w", stream, afterSeq, err)
	}
	return page, nil
}
