package ndjson

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/flanksource/commons-db/recordstore"
)

type PageReaderOptions struct {
	Dir string
	Now func() time.Time
}

type pageReader struct{ backend *Backend }

// OpenPageReader connects a page reader to a directory without creating it or
// enabling stream mutation or cleanup.
func OpenPageReader(options PageReaderOptions) (recordstore.PageReadCloser, error) {
	if strings.TrimSpace(options.Dir) == "" {
		return nil, fmt.Errorf("ndjson recordstore page reader requires a directory")
	}
	dir, err := filepath.Abs(options.Dir)
	if err != nil {
		return nil, fmt.Errorf("ndjson recordstore page reader: resolve %s: %w", options.Dir, err)
	}
	now := options.Now
	if now == nil {
		now = time.Now
	}
	return &pageReader{backend: &Backend{dir: dir, now: now}}, nil
}

func (r *pageReader) ReadPage(ctx context.Context, stream string, req recordstore.PageRequest) (recordstore.Page, error) {
	return r.backend.ReadPage(ctx, stream, req)
}

func (*pageReader) Close() error { return nil }
