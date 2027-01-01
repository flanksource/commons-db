package githubevents

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"time"

	"github.com/flanksource/commons-db/db/sqlitetable"
	sqlitedb "github.com/flanksource/commons-db/sqlite"
)

const refreshesTable = "github_refreshes"

// tables keep the caches' rows in SQLite, one table a collection, so that a
// process starts with the rows the last one had. Without a database it keeps
// nothing.
type tables struct{ db *sqlitedb.DB }

// change is a row to write, or to remove when row is nil.
type change struct {
	table, account, id string
	repositoryID       int64
	at                 time.Time
	row                []byte
	// l0 makes the same change in the collection.
	l0 func(context.Context) error
}

func (t tables) create(ctx context.Context, names ...string) error {
	if t.db == nil {
		return nil
	}
	return t.write(ctx, func(tx *sql.Tx) error {
		for _, name := range names {
			if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS `+name+` (account TEXT NOT NULL, id TEXT NOT NULL,
				repository_id INTEGER NOT NULL, at TEXT NOT NULL, row TEXT NOT NULL, PRIMARY KEY (account, id))`); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS `+refreshesTable+` (account TEXT NOT NULL, repository_id INTEGER NOT NULL,
			at INTEGER NOT NULL, PRIMARY KEY (account, repository_id))`)
		return err
	})
}

func (t tables) write(ctx context.Context, fn func(*sql.Tx) error) error {
	err := t.db.Write(func(writer *sql.DB) error {
		tx, err := writer.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if err := fn(tx); err != nil {
			return errors.Join(err, tx.Rollback())
		}
		return tx.Commit()
	})
	if err != nil {
		return fmt.Errorf("github caches in %s: %w", t.db.Path(), err)
	}
	return nil
}

// save makes changes in one transaction.
func (t tables) save(ctx context.Context, changes []change) error {
	if t.db == nil || len(changes) == 0 {
		return nil
	}
	return t.write(ctx, func(tx *sql.Tx) error {
		for _, c := range changes {
			var err error
			if c.row == nil {
				_, err = tx.ExecContext(ctx, `DELETE FROM `+c.table+` WHERE account = ? AND id = ?`, c.account, c.id)
			} else {
				_, err = tx.ExecContext(ctx, `INSERT INTO `+c.table+` (account, id, repository_id, at, row) VALUES (?, ?, ?, ?, ?)
					ON CONFLICT (account, id) DO UPDATE SET repository_id = excluded.repository_id, at = excluded.at, row = excluded.row`,
					c.account, c.id, c.repositoryID, sqlitetable.FormatTime(c.at), string(c.row))
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// load reads every row of table.
func load[T any](ctx context.Context, t tables, table string) iter.Seq2[Row[T], error] {
	return func(yield func(Row[T], error) bool) {
		if t.db == nil {
			return
		}
		rows, err := t.db.Reader().QueryContext(ctx, `SELECT row FROM `+table)
		if err != nil {
			yield(Row[T]{}, fmt.Errorf("read %s: %w", table, err))
			return
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var data []byte
			var row Row[T]
			err := rows.Scan(&data)
			if err == nil {
				err = json.Unmarshal(data, &row)
			}
			if err != nil {
				yield(row, fmt.Errorf("read a row of %s: %w", table, err))
				return
			}
			if !yield(row, nil) {
				return
			}
		}
		if err := rows.Err(); err != nil {
			yield(Row[T]{}, fmt.Errorf("read %s: %w", table, err))
		}
	}
}

// refreshed is when each repository was last read from the API.
func (t tables) refreshed(ctx context.Context) (map[repositoryRef]time.Time, error) {
	out := map[repositoryRef]time.Time{}
	if t.db == nil {
		return out, nil
	}
	rows, err := t.db.Reader().QueryContext(ctx, `SELECT account, repository_id, at FROM `+refreshesTable)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", refreshesTable, err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var ref repositoryRef
		var at int64
		if err := rows.Scan(&ref.account, &ref.id, &at); err != nil {
			return nil, fmt.Errorf("read %s: %w", refreshesTable, err)
		}
		out[ref] = time.UnixMilli(at)
	}
	return out, rows.Err()
}

func (t tables) setRefreshed(ctx context.Context, ref repositoryRef, at time.Time) error {
	if t.db == nil {
		return nil
	}
	return t.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO `+refreshesTable+` (account, repository_id, at) VALUES (?, ?, ?)
			ON CONFLICT (account, repository_id) DO UPDATE SET at = excluded.at`, ref.account, ref.id, at.UnixMilli())
		return err
	})
}
