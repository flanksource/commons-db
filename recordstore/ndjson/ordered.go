package ndjson

import (
	"context"
	"errors"
	"fmt"
	"io/fs"

	"github.com/flanksource/commons-db/recordstore"
)

var _ recordstore.PageReader = (*Backend)(nil)

var errPageGenerationChanged = errors.New("record stream generation changed while opening its page")

// ReadPage reads the sidecar and its file without applying retention. The
// writer alone removes expired streams.
func (b *Backend) ReadPage(ctx context.Context, stream string, req recordstore.PageRequest) (recordstore.Page, error) {
	if err := recordstore.ValidateStream(stream); err != nil {
		return recordstore.Page{}, err
	}
	if err := req.Validate(); err != nil {
		return recordstore.Page{}, err
	}
	if err := ctx.Err(); err != nil {
		return recordstore.Page{}, err
	}
	page, err := b.readPage(ctx, stream, req)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errPageGenerationChanged) {
		// A writer can replace the file named by the sidecar during trim or
		// seal, in which case the new sidecar names the readable snapshot.
		return b.readPage(ctx, stream, req)
	}
	return page, err
}

func (b *Backend) readPage(ctx context.Context, stream string, req recordstore.PageRequest) (recordstore.Page, error) {
	unlock := b.locks.Lock(stream)
	state, err := b.findSidecar(stream)
	if err != nil {
		unlock()
		return recordstore.Page{}, err
	}
	if state.Expired(b.now()) {
		unlock()
		return recordstore.Page{}, fmt.Errorf("stream %q expired at %s: %w", stream, state.ExpiresAt, recordstore.ErrNotFound)
	}
	if err := req.CheckRetention(state.Meta); err != nil {
		unlock()
		return recordstore.Page{}, err
	}
	first, last := pageBounds(state.Meta, req)
	if first > last {
		unlock()
		return recordstore.Page{Meta: state.Meta}, nil
	}
	lines, _, file, err := b.linesFrom(state, first)
	unlock()
	if err != nil {
		return recordstore.Page{}, err
	}
	defer func() { _ = file.Close() }()
	latest, err := readSidecar(b.metaPath(state.Kind, stream))
	if err != nil {
		return recordstore.Page{}, err
	}
	if latest.Generation != state.Generation {
		return recordstore.Page{}, fmt.Errorf("stream %q: %w", stream, errPageGenerationChanged)
	}
	page := recordstore.Page{Meta: state.Meta, Rows: make([]recordstore.SequencedRow, 0, last-first+1)}
	err = scanLines(lines, b.dataPath(state), first, last, func(seq int64, row recordstore.Row) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		page.Rows = append(page.Rows, recordstore.SequencedRow{Seq: seq, Row: row})
		return nil
	})
	if err != nil {
		return recordstore.Page{}, err
	}
	return page, nil
}

func pageBounds(meta recordstore.Meta, req recordstore.PageRequest) (first, last int64) {
	if req.AfterSeq != nil {
		if *req.AfterSeq >= meta.HighSeq {
			return 1, 0
		}
		first = *req.AfterSeq + 1
		return first, first + min(meta.HighSeq-first, int64(req.Limit)-1)
	}
	last = meta.HighSeq
	if req.BeforeSeq != nil {
		if *req.BeforeSeq <= meta.LowSeq {
			return 1, 0
		}
		last = min(meta.HighSeq, *req.BeforeSeq-1)
	}
	return max(meta.LowSeq, last-int64(req.Limit)+1), last
}
