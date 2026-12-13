package recordstore

import (
	"context"
	"errors"
	"fmt"
	"io"
)

// ErrPageCursorExpired means retention removed rows after a forward cursor.
var ErrPageCursorExpired = errors.New("recordstore page cursor expired")

// PageRequest selects rows adjacent to an exclusive sequence bound. With both
// bounds omitted, it selects the tail. All results are in ascending seq order.
type PageRequest struct {
	BeforeSeq *int64
	AfterSeq  *int64
	Limit     int
}

func (r PageRequest) Validate() error {
	if r.Limit < 1 || r.Limit > 256 {
		return fmt.Errorf("recordstore page limit must be between 1 and 256, got %d", r.Limit)
	}
	if r.BeforeSeq != nil && r.AfterSeq != nil {
		return fmt.Errorf("recordstore page cannot specify before and after together")
	}
	return nil
}

// CheckRetention rejects a forward page if its start precedes the first
// retained row. The cursor immediately before the retained range is valid.
func (r PageRequest) CheckRetention(meta Meta) error {
	if r.AfterSeq != nil && *r.AfterSeq < meta.LowSeq-1 {
		return fmt.Errorf("stream %q: seq %d predates retained rows starting at seq %d: %w", meta.Stream, *r.AfterSeq, meta.LowSeq, ErrPageCursorExpired)
	}
	return nil
}

type SequencedRow struct {
	Seq int64
	Row Row
}

type Page struct {
	Meta Meta
	Rows []SequencedRow
}

// PageReader reads bounded pages and their metadata from a consistent
// snapshot. It must not mutate streams and reports expired streams as absent.
type PageReader interface {
	ReadPage(context.Context, string, PageRequest) (Page, error)
}

// PageReadCloser is a read-only page reader with its resource lifecycle.
type PageReadCloser interface {
	PageReader
	io.Closer
}
