package duckdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/flanksource/commons-db/recordstore"
)

// Trim removes the rows appended before before.
func (b *Backend) Trim(ctx context.Context, stream string, before time.Time) (recordstore.Meta, error) {
	if err := recordstore.ValidateStream(stream); err != nil {
		return recordstore.Meta{}, err
	}
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	var meta recordstore.Meta
	err := inTx(ctx, b.db, fmt.Sprintf("stream %q: trim", stream), func(tx *sql.Tx) error {
		var err error
		if meta, err = liveMeta(ctx, tx, stream, b.now()); err != nil {
			return err
		}
		if meta, err = trimTx(ctx, tx, meta, before); err != nil {
			return err
		}
		return upsertMeta(ctx, tx, meta)
	})
	return meta, err
}

// trimTx removes, in tx, every append of meta's stream up to the last one made
// before before, and returns the metadata after.
func trimTx(ctx context.Context, tx *sql.Tx, meta recordstore.Meta, before time.Time) (recordstore.Meta, error) {
	var last sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT MAX(last_seq) FROM record_appends WHERE stream_id = ? AND appended_at < ?`,
		meta.Stream, before.UnixNano()).Scan(&last); err != nil {
		return recordstore.Meta{}, fmt.Errorf("stream %q: find appends before %s: %w", meta.Stream, before, err)
	}
	lowSeq := last.Int64 + 1
	if !last.Valid || lowSeq <= meta.LowSeq {
		return meta, nil
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM record_rows WHERE stream_id = ? AND seq < ?`, meta.Stream, lowSeq)
	if err != nil {
		return recordstore.Meta{}, fmt.Errorf("stream %q: trim rows below seq %d: %w", meta.Stream, lowSeq, err)
	}
	removed, err := result.RowsAffected()
	if err != nil {
		return recordstore.Meta{}, fmt.Errorf("stream %q: count rows trimmed below seq %d: %w", meta.Stream, lowSeq, err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM record_appends WHERE stream_id = ? AND last_seq < ?`, meta.Stream, lowSeq); err != nil {
		return recordstore.Meta{}, fmt.Errorf("stream %q: trim append times below seq %d: %w", meta.Stream, lowSeq, err)
	}
	meta.LowSeq, meta.HighSeq = lowSeq, max(meta.HighSeq, lowSeq-1)
	meta.Total -= removed
	return meta, nil
}

// Expire moves stream's expiry to ttl from now.
func (b *Backend) Expire(ctx context.Context, stream string, ttl time.Duration) error {
	if err := recordstore.ValidateTTL(ttl); err != nil {
		return err
	}
	if err := recordstore.ValidateStream(stream); err != nil {
		return err
	}
	now := b.now()
	return b.updateLive(ctx, stream, "expire", `UPDATE record_streams SET expires_at = ? WHERE stream_id = ?`,
		now.Add(ttl).UnixNano(), stream)
}

// Seal marks stream complete. Sealing a sealed stream changes nothing.
func (b *Backend) Seal(ctx context.Context, stream string) error {
	if err := recordstore.ValidateStream(stream); err != nil {
		return err
	}
	return b.updateLive(ctx, stream, "seal",
		`UPDATE record_streams SET sealed = true, updated_at = CASE WHEN sealed THEN updated_at ELSE ? END WHERE stream_id = ?`,
		b.now().UnixNano(), stream)
}

// Reopen resumes stream's sealed generation, which must still be generation.
func (b *Backend) Reopen(ctx context.Context, stream, generation string) error {
	if err := recordstore.ValidateStream(stream); err != nil {
		return err
	}
	if generation == "" {
		return fmt.Errorf("stream %q: reopen requires a generation", stream)
	}
	err := b.updateLive(ctx, stream, "reopen",
		`UPDATE record_streams SET sealed = false, updated_at = ? WHERE stream_id = ? AND generation = ? AND sealed`,
		b.now().UnixNano(), stream, generation)
	if errors.Is(err, recordstore.ErrNotFound) {
		return fmt.Errorf("stream %q: sealed generation %q was not found: %w", stream, generation, err)
	}
	return err
}

// updateLive runs statement, whose WHERE clause it extends to streams that
// have not expired, and refuses with ErrNotFound when it changed no stream.
func (b *Backend) updateLive(ctx context.Context, stream, what, statement string, args ...any) error {
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	now := b.now().UnixNano()
	result, err := b.db.ExecContext(ctx, statement+` AND (expires_at IS NULL OR expires_at > ?)`, append(args, now)...)
	if err != nil {
		return fmt.Errorf("stream %q: %s: %w", stream, what, err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("stream %q: %s: count streams changed: %w", stream, what, err)
	}
	if affected == 0 {
		return fmt.Errorf("stream %q: %w", stream, recordstore.ErrNotFound)
	}
	return nil
}

// Delete removes stream and its rows immediately.
func (b *Backend) Delete(ctx context.Context, stream string) error {
	if err := recordstore.ValidateStream(stream); err != nil {
		return err
	}
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	return inTx(ctx, b.db, fmt.Sprintf("stream %q: delete", stream), func(tx *sql.Tx) error {
		if _, err := loadMeta(ctx, tx, stream); err != nil {
			return err
		}
		return removeStream(ctx, tx, stream)
	})
}
