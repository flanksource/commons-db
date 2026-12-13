package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/flanksource/commons-db/recordstore"
	sqlitedb "github.com/flanksource/commons-db/sqlite"
)

type PageReaderOptions struct {
	Path   string
	Schema recordstore.SchemaResolver
	Now    func() time.Time
}

type pageReader struct {
	database *sql.DB
	schema   recordstore.SchemaResolver
	now      func() time.Time
	path     string
}

// OpenPageReader opens the existing versioned catalog over a query-only
// connection pool. Its options and return type expose only read capabilities.
func OpenPageReader(options PageReaderOptions) (recordstore.PageReadCloser, error) {
	if strings.TrimSpace(options.Path) == "" || options.Schema == nil {
		return nil, fmt.Errorf("sqlite recordstore page reader requires a path and schema resolver")
	}
	path, err := openPath(Options{Path: options.Path, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	database, err := sql.Open("sqlite", sqlitedb.ReadOnlyDSN(path))
	if err != nil {
		return nil, fmt.Errorf("sqlite recordstore page reader %s: %w", path, err)
	}
	if _, err := inspectCatalog(context.Background(), database, path, catalogVersion); err != nil {
		return nil, errors.Join(fmt.Errorf("sqlite recordstore page reader %s: %w", path, err), database.Close())
	}
	now := options.Now
	if now == nil {
		now = time.Now
	}
	return &pageReader{database: database, schema: options.Schema, now: now, path: path}, nil
}

func (r *pageReader) Close() error { return r.database.Close() }
