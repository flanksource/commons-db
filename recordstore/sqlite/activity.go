package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	sqlitedb "github.com/flanksource/commons-db/sqlite"
)

const ActivityRetention = 30 * 24 * time.Hour

type ActivityMinute struct {
	Start time.Time
	Count int64
}

type Activity struct {
	Since   time.Time
	Latest  time.Time
	Minutes []ActivityMinute
}

func createActivity(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS record_activity (
		minute INTEGER PRIMARY KEY, count INTEGER NOT NULL);
		CREATE TABLE IF NOT EXISTS record_activity_bounds (
		id INTEGER PRIMARY KEY CHECK (id = 1), first_minute INTEGER NOT NULL, last_minute INTEGER NOT NULL);`)
	return err
}

func recordActivity(ctx context.Context, tx *sql.Tx, at time.Time, count int64) error {
	minute := at.Truncate(time.Minute).Unix()
	_, err := tx.ExecContext(ctx, `INSERT INTO record_activity (minute, count) VALUES (?, ?)
		ON CONFLICT(minute) DO UPDATE SET count = count + excluded.count`, minute, count)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO record_activity_bounds (id, first_minute, last_minute) VALUES (1, ?, ?)
		ON CONFLICT(id) DO UPDATE SET first_minute = MIN(first_minute, excluded.first_minute), last_minute = MAX(last_minute, excluded.last_minute)`, minute, minute)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM record_activity WHERE minute < (SELECT last_minute FROM record_activity_bounds WHERE id = 1) - ?`, int64(ActivityRetention/time.Second))
	return err
}

// RecordQuery increments a sidecar's counter. Separate connections and processes
// share the same SQLite transaction and never update the record database.
func RecordQuery(ctx context.Context, path string, at time.Time) (err error) {
	db, err := sql.Open("sqlite", sqlitedb.FileURI(path)+"?_pragma=busy_timeout(1000)&_txlock=immediate")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	return inTx(ctx, db, "record query activity", func(tx *sql.Tx) error {
		if err := createActivity(ctx, tx); err != nil {
			return err
		}
		return recordActivity(ctx, tx, at, 1)
	})
}

// ReadActivity reads [from, until) from a physical record database or query
// sidecar. A SQLite file created before tracking has no observations.
func ReadActivity(ctx context.Context, path string, from, until time.Time) (activity Activity, err error) {
	db, err := sql.Open("sqlite", sqlitedb.ReadOnlyDSN(path))
	if err != nil {
		return Activity{}, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Activity{}, err
	}
	defer func() { _ = tx.Rollback() }()
	activity, err = readActivity(ctx, tx, from, until)
	if err != nil {
		return Activity{}, fmt.Errorf("read activity in %s: %w", path, err)
	}
	return activity, tx.Commit()
}

func readActivity(ctx context.Context, tx *sql.Tx, from, until time.Time) (Activity, error) {
	var tables int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_schema WHERE type = 'table' AND name = 'record_activity_bounds'`).Scan(&tables); err != nil || tables == 0 {
		return Activity{}, err
	}
	var first, last int64
	err := tx.QueryRowContext(ctx, `SELECT first_minute, last_minute FROM record_activity_bounds WHERE id = 1`).Scan(&first, &last)
	if errors.Is(err, sql.ErrNoRows) {
		return Activity{}, nil
	}
	if err != nil {
		return Activity{}, err
	}
	activity := Activity{Since: time.Unix(first, 0).UTC(), Latest: time.Unix(last, 0).UTC()}
	if !from.Before(until) {
		return activity, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT minute, count FROM record_activity WHERE minute >= ? AND minute < ? ORDER BY minute`, from.Unix(), until.Unix())
	if err != nil {
		return Activity{}, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var minute, count int64
		if err := rows.Scan(&minute, &count); err != nil {
			return Activity{}, err
		}
		activity.Minutes = append(activity.Minutes, ActivityMinute{Start: time.Unix(minute, 0).UTC(), Count: count})
	}
	return activity, rows.Err()
}
