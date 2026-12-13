// Package ordered adapts recordstore pages to a Clicky ordered source.
package ordered

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/flanksource/clicky/cache/ordered"
	"github.com/flanksource/commons-db/recordstore"
)

type Source[T any] struct {
	reader recordstore.PageReader
	mapRow func(int64, recordstore.Row) (ordered.Record[T], error)
}

// New adapts a SQLite or NDJSON page reader to a typed source. The result uses
// the stream sequence for its order and defaults the ID to that sequence when
// the mapper omits it. A mapper should supply the logical ID for keyed rows.
func New[T any](reader recordstore.PageReader, mapRow func(int64, recordstore.Row) (ordered.Record[T], error)) (*Source[T], error) {
	if reader == nil || mapRow == nil {
		return nil, fmt.Errorf("ordered recordstore source requires a page reader and a row mapper")
	}
	return &Source[T]{reader: reader, mapRow: mapRow}, nil
}

func (s *Source[T]) Read(ctx context.Context, req ordered.ReadRequest) (ordered.Page[T], error) {
	if err := req.Validate(); err != nil {
		return ordered.Page[T]{}, err
	}
	read := recordstore.PageRequest{Limit: req.Limit}
	if req.Before != nil {
		read.BeforeSeq = &req.Before.Order
	}
	if req.After != nil {
		read.AfterSeq = &req.After.Order
	}
	page, err := s.reader.ReadPage(ctx, req.Partition, read)
	if errors.Is(err, recordstore.ErrPageCursorExpired) {
		return ordered.Page[T]{}, fmt.Errorf("%w: %w", ordered.ErrPageCursorExpired, err)
	}
	if err != nil && !errors.Is(err, recordstore.ErrNotFound) {
		return ordered.Page[T]{}, err
	}
	if req.Generation != "" && req.Generation != page.Meta.Generation {
		return ordered.Page[T]{}, fmt.Errorf("stream %q: %w", req.Partition, ordered.ErrGenerationChanged)
	}
	if errors.Is(err, recordstore.ErrNotFound) {
		return ordered.Page[T]{}, nil
	}
	result := ordered.Page[T]{
		Generation: page.Meta.Generation, Rows: make([]ordered.Record[T], 0, len(page.Rows)),
		Total: page.Meta.Total, TotalKnown: true,
	}
	for _, row := range page.Rows {
		record, err := s.mapRow(row.Seq, row.Row)
		if err != nil {
			return ordered.Page[T]{}, fmt.Errorf("stream %q seq %d: %w", req.Partition, row.Seq, err)
		}
		record.Cursor.Order = row.Seq
		if record.Cursor.ID == "" {
			record.Cursor.ID = strconv.FormatInt(row.Seq, 10)
		}
		result.Rows = append(result.Rows, record)
	}
	return result, nil
}
