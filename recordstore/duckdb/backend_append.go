package duckdb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/flanksource/commons-db/recordstore"
)

// keyChunk bounds the parameters of one key lookup, replacement or insert.
const keyChunk = 256

// appendWrite is an append checked against its kind before its transaction
// begins: the rows encoded as JSON, their keys and the retention it applies.
type appendWrite struct {
	schema    recordstore.KindSchema
	encoded   []string
	keys      []string
	retention time.Duration
}

// Append numbers the rows it keeps after the stream's high seq.
func (b *Backend) Append(ctx context.Context, stream, kind string, rows []recordstore.Row) (recordstore.AppendResult, error) {
	if err := recordstore.ValidateAppend(stream, kind); err != nil {
		return recordstore.AppendResult{}, err
	}
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	now := b.now()
	existing, err := loadMeta(ctx, b.db, stream)
	switch {
	case errors.Is(err, recordstore.ErrNotFound):
	case err != nil:
		return recordstore.AppendResult{}, err
	case !existing.Expired(now) && existing.Kind != kind:
		return recordstore.AppendResult{}, fmt.Errorf("stream %q holds kind %q, not %q", stream, existing.Kind, kind)
	}
	write, err := b.planAppend(stream, kind, rows)
	if err != nil {
		return recordstore.AppendResult{}, err
	}
	var result recordstore.AppendResult
	err = inTx(ctx, b.db, fmt.Sprintf("stream %q: append", stream), func(tx *sql.Tx) error {
		result, err = b.appendTx(ctx, tx, stream, write, now)
		return err
	})
	return result, err
}

// planAppend resolves kind and checks and encodes rows against it.
func (b *Backend) planAppend(stream, kind string, rows []recordstore.Row) (appendWrite, error) {
	schema, err := recordstore.ResolveKind(b.schema, kind)
	if err != nil {
		return appendWrite{}, fmt.Errorf("stream %q: %w", stream, err)
	}
	if len(schema.Options.Compact) > 0 {
		return appendWrite{}, fmt.Errorf("stream %q: kind %q compacts its rows, which the duckdb backend does not: %w", stream, kind, recordstore.ErrUnsupported)
	}
	retention, err := schema.RetentionTTL(b.ttl)
	if err != nil {
		return appendWrite{}, fmt.Errorf("stream %q: %w", stream, err)
	}
	keys, err := schema.RowKeys(rows)
	if err != nil {
		return appendWrite{}, fmt.Errorf("stream %q: %w", stream, err)
	}
	encoded := make([]string, len(rows))
	for index, row := range rows {
		data, err := json.Marshal(row)
		if err != nil {
			return appendWrite{}, fmt.Errorf("stream %q row %d: encode: %w", stream, index, err)
		}
		encoded[index] = string(data)
	}
	return appendWrite{schema: schema, encoded: encoded, keys: keys, retention: retention}, nil
}

// appendTx trims what the kind's retention let go, skips or replaces the rows
// whose keys the stream holds, and numbers the rows it keeps after the high
// seq, writing them with the stream's metadata in tx.
func (b *Backend) appendTx(ctx context.Context, tx *sql.Tx, stream string, write appendWrite, now time.Time) (recordstore.AppendResult, error) {
	meta, err := b.openStream(ctx, tx, stream, write.schema.Kind, now)
	if err != nil {
		return recordstore.AppendResult{}, err
	}
	if write.retention > 0 {
		if meta, err = trimTx(ctx, tx, meta, now.Add(-write.retention)); err != nil {
			return recordstore.AppendResult{}, err
		}
		expires := now.Add(write.retention)
		meta.ExpiresAt = &expires
	}
	var result recordstore.AppendResult
	encoded, keys := write.encoded, write.keys
	if write.schema.Options.OnConflict == recordstore.OnConflictReplace {
		result.Replaced, err = replaceStoredRows(ctx, tx, stream, keys)
	} else {
		encoded, keys, result.Skipped, err = unstoredRows(ctx, tx, stream, write)
	}
	if err != nil {
		return recordstore.AppendResult{}, err
	}
	result.Window = recordstore.Window{From: meta.HighSeq + 1, To: meta.HighSeq + int64(len(encoded))}
	if err := insertRows(ctx, tx, stream, result.Window.From, encoded, keys, now); err != nil {
		return recordstore.AppendResult{}, err
	}
	meta.Total += int64(len(encoded)) - result.Replaced
	meta.HighSeq, meta.UpdatedAt = result.Window.To, now
	return result, upsertMeta(ctx, tx, meta)
}

// openStream reads stream for a write, removing an expired incarnation, or
// starts it under kind.
func (b *Backend) openStream(ctx context.Context, tx *sql.Tx, stream, kind string, now time.Time) (recordstore.Meta, error) {
	meta, err := loadMeta(ctx, tx, stream)
	if err == nil && meta.Expired(now) {
		if err := removeStream(ctx, tx, stream); err != nil {
			return recordstore.Meta{}, err
		}
		err = recordstore.ErrNotFound
	}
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
		return recordstore.Meta{}, fmt.Errorf("stream %q holds kind %q, not %q", stream, meta.Kind, kind)
	}
	return meta, recordstore.RefuseSealed(meta)
}

// unstoredRows is the append's rows whose keys the stream does not hold, read
// in the append's own transaction, with their keys and how many it skipped.
func unstoredRows(ctx context.Context, tx *sql.Tx, stream string, write appendWrite) ([]string, []string, int64, error) {
	if write.keys == nil {
		return write.encoded, nil, 0, nil
	}
	stored := make(map[string]bool, len(write.keys))
	for _, chunk := range chunks(write.keys) {
		rows, err := tx.QueryContext(ctx, `SELECT row_key FROM record_rows WHERE stream_id = ? AND row_key IN (`+placeholders(len(chunk))+`)`,
			append([]any{stream}, anys(chunk)...)...)
		if err != nil {
			return nil, nil, 0, fmt.Errorf("stream %q: look up keys: %w", stream, err)
		}
		for rows.Next() {
			var key string
			if err := rows.Scan(&key); err != nil {
				return nil, nil, 0, errors.Join(fmt.Errorf("stream %q: look up keys: %w", stream, err), rows.Close())
			}
			stored[key] = true
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return nil, nil, 0, fmt.Errorf("stream %q: look up keys: %w", stream, err)
		}
	}
	var kept, keptKeys []string
	var skipped int64
	for index, key := range write.keys {
		if stored[key] {
			skipped++
			continue
		}
		kept, keptKeys = append(kept, write.encoded[index]), append(keptKeys, key)
	}
	return kept, keptKeys, skipped, nil
}

// replaceStoredRows removes, in tx, the rows of stream whose key is one of
// keys, and returns how many it removed.
func replaceStoredRows(ctx context.Context, tx *sql.Tx, stream string, keys []string) (int64, error) {
	var replaced int64
	for _, chunk := range chunks(keys) {
		result, err := tx.ExecContext(ctx, `DELETE FROM record_rows WHERE stream_id = ? AND row_key IN (`+placeholders(len(chunk))+`)`,
			append([]any{stream}, anys(chunk)...)...)
		if err != nil {
			return 0, fmt.Errorf("stream %q: replace rows: %w", stream, err)
		}
		removed, err := result.RowsAffected()
		if err != nil {
			return 0, fmt.Errorf("stream %q: count replaced rows: %w", stream, err)
		}
		replaced += removed
	}
	return replaced, nil
}

// insertRows stores encoded from seq from on, with keys when the kind is
// keyed, and records when they were appended.
func insertRows(ctx context.Context, tx *sql.Tx, stream string, from int64, encoded, keys []string, now time.Time) error {
	if len(encoded) == 0 {
		return nil
	}
	for start := 0; start < len(encoded); start += keyChunk {
		end := min(start+keyChunk, len(encoded))
		args := make([]any, 0, 4*(end-start))
		for index := start; index < end; index++ {
			var key any
			if keys != nil {
				key = keys[index]
			}
			args = append(args, stream, from+int64(index), key, encoded[index])
		}
		values := strings.TrimSuffix(strings.Repeat("(?, ?, ?, ?), ", end-start), ", ")
		if _, err := tx.ExecContext(ctx, `INSERT INTO record_rows (stream_id, seq, row_key, row_json) VALUES `+values, args...); err != nil {
			return fmt.Errorf("stream %q: insert rows: %w", stream, err)
		}
	}
	last := from + int64(len(encoded)) - 1
	if _, err := tx.ExecContext(ctx, `INSERT INTO record_appends (stream_id, last_seq, appended_at) VALUES (?, ?, ?)`,
		stream, last, now.UnixNano()); err != nil {
		return fmt.Errorf("stream %q: record append time: %w", stream, err)
	}
	return nil
}

func chunks(keys []string) [][]string {
	var out [][]string
	for start := 0; start < len(keys); start += keyChunk {
		out = append(out, keys[start:min(start+keyChunk, len(keys))])
	}
	return out
}

func placeholders(count int) string {
	return strings.TrimSuffix(strings.Repeat("?, ", count), ", ")
}

func anys(values []string) []any {
	out := make([]any, len(values))
	for index, value := range values {
		out[index] = value
	}
	return out
}
