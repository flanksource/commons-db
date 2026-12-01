package sqlite

import (
	"context"
	"database/sql"
	"fmt"
)

// optimize has SQLite refresh the planner statistics of every table whose row
// count has moved enough to matter, sampling under SQLite's own analysis limit.
// Without statistics SQLite takes stream_id = ? to match ten rows, so in a file
// holding one large stream a seq window over the primary key outranks a key or
// declared index, and a lookup of a few rows scans the whole stream.
func (b *Backend) optimize(ctx context.Context) error {
	err := b.database.Write(func(writer *sql.DB) error {
		_, err := writer.ExecContext(ctx, `PRAGMA optimize=0x10002`)
		return err
	})
	if err != nil {
		return fmt.Errorf("sqlite record store %s: refresh planner statistics: %w", b.Path(), err)
	}
	return nil
}
