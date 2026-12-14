package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/flanksource/commons-db/db/sqlitetable"
	"github.com/flanksource/commons-db/sqlite"
)

// session is one query's in-memory db: one connection, since attached dbs and
// TEMP views belong to the connection that made them.
type session struct {
	db   *sql.DB
	conn *sql.Conn
}

func newSession(ctx context.Context) (*session, error) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return &session{db: db, conn: conn}, nil
}

// close waits for rows still reading the connection to close, then closes
// the db.
func (s *session) close() error {
	return errors.Join(s.conn.Close(), s.db.Close())
}

// attach attaches the db file at path read-only as alias.
func (s *session) attach(ctx context.Context, path, alias string) error {
	if _, err := s.conn.ExecContext(ctx, `ATTACH DATABASE ? AS `+sqlitetable.QuoteIdentifier(alias), sqlite.FileURI(path)+"?mode=ro"); err != nil {
		return fmt.Errorf("chunklog engine: attach %s: %w", path, err)
	}
	return nil
}

func (s *session) strings(ctx context.Context, statement string) ([]string, error) {
	rows, err := s.conn.QueryContext(ctx, statement)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return nil, err
		}
		out = append(out, value)
	}
	return out, rows.Err()
}

// attachProbeCeiling stops the probe of a build that would attach without end.
const attachProbeCeiling = 1024

var attachLimit = sync.OnceValues(func() (int, error) {
	s, err := newSession(context.Background())
	if err != nil {
		return 0, err
	}
	defer func() { _ = s.close() }()
	for count := 0; count < attachProbeCeiling; count++ {
		_, err := s.conn.ExecContext(context.Background(), fmt.Sprintf(`ATTACH DATABASE ':memory:' AS a%d`, count))
		if err != nil && strings.Contains(err.Error(), "too many attached databases") {
			return count, nil
		}
		if err != nil {
			return 0, fmt.Errorf("chunklog engine: probe sqlite attach limit: %w", err)
		}
	}
	return 0, fmt.Errorf("chunklog engine: sqlite attached %d databases without reaching its limit", attachProbeCeiling)
})

// AttachLimit is how many databases one sqlite connection of this build can
// attach, measured once by attaching until sqlite refuses.
func AttachLimit() (int, error) { return attachLimit() }

func checkAttachLimit(partitions int, withLive bool) error {
	limit, err := AttachLimit()
	if err != nil {
		return err
	}
	needed := partitions
	if withLive {
		needed++
	}
	if needed > limit {
		return fmt.Errorf("chunklog engine: the range needs %d attached databases (%d partitions, live db %t) but sqlite attaches at most %d; widen the sqlite tier's Partition or narrow the range", needed, partitions, withLive, limit)
	}
	return nil
}
