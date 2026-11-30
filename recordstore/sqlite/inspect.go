package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"time"

	"github.com/flanksource/commons-db/db/sqlitetable"
	sqlitedb "github.com/flanksource/commons-db/sqlite"
)

type KindCount struct {
	Kind  string `json:"kind"`
	Count int64  `json:"count"`
}

type Inspection struct {
	Version int
	Kinds   []KindCount
}

// Inspect reads retained stream counts from a physical SQLite recordstore.
// The stable stream metadata columns can also be read from archived catalogs.
func Inspect(ctx context.Context, path string, now time.Time) (info Inspection, err error) {
	db, err := sql.Open("sqlite", sqlitedb.ReadOnlyDSN(path))
	if err != nil {
		return Inspection{}, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	if err := db.QueryRowContext(ctx, `SELECT version FROM record_store_format WHERE key = 1`).Scan(&info.Version); err != nil {
		return Inspection{}, fmt.Errorf("read record store format in %s: %w", path, err)
	}
	rows, err := db.QueryContext(ctx, `SELECT kind, SUM(total) FROM record_streams
		WHERE expires_at IS NULL OR expires_at > ? GROUP BY kind ORDER BY kind`, sqlitetable.FormatTime(now))
	if err != nil {
		return Inspection{}, fmt.Errorf("read stream counts in %s: %w", path, err)
	}
	defer func() { _ = rows.Close() }()
	info.Kinds = []KindCount{}
	for rows.Next() {
		var kind KindCount
		if err := rows.Scan(&kind.Kind, &kind.Count); err != nil {
			return Inspection{}, err
		}
		info.Kinds = append(info.Kinds, kind)
	}
	return info, rows.Err()
}
