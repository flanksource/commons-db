package recordresults

import (
	"context"
	"fmt"
	"reflect"

	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/recordstore"
)

// RecordSink is a query.RowSink writing one execution's rows into one stream
// of a dynamic kind, a page per append as the provider reads it, so the store
// rather than the caller's memory holds a result of any size.
//
// Open declares the kind from the profile's columns, serves it through the
// registry like any result type, removes what the stream held and appends
// nothing, which creates the kind's table even when no row follows. Executing again through a fresh sink on the same kind and stream
// replaces the stream with the new read. A value whose type differs from its
// column's fails the write with recordstore.ErrSchemaMismatch.
type RecordSink struct {
	results  *Results
	recorded Recorded
}

// Recorded is what a RecordSink wrote: its kind and stream, how many rows, and
// whether the provider capped its own read, leaving the stream short.
type Recorded struct {
	Kind      string `json:"kind"`
	Stream    string `json:"stream"`
	Rows      int64  `json:"rowCount"`
	Truncated bool   `json:"truncated"`
}

var _ query.RowSink = (*RecordSink)(nil)

// RecordSink is a sink into stream, of kind.
func (r *Results) RecordSink(kind, stream string) (*RecordSink, error) {
	if err := recordstore.ValidateAppend(stream, kind); err != nil {
		return nil, err
	}
	return &RecordSink{results: r, recorded: Recorded{Kind: kind, Stream: stream}}, nil
}

// Open declares the kind — dynamic, its declared columns the profile's — and
// serves it as the result profile <prefix>/<kind> (Registry.RecordKind), then
// replaces the stream with an empty one.
func (s *RecordSink) Open(ctx context.Context, columns []query.ColumnDef) error {
	kind, stream := s.recorded.Kind, s.recorded.Stream
	if err := s.results.Registry.RecordKind(kind, declaredColumns(columns)); err != nil {
		return err
	}
	if len(columns) > 0 {
		if err := s.results.Registry.PresentKind(ctx, kind, columns); err != nil {
			return err
		}
	}
	if err := s.results.DeleteStream(ctx, stream, kind); err != nil {
		return fmt.Errorf("replace stream %q: %w", stream, err)
	}
	if _, err := s.results.Backend.Append(ctx, stream, kind, nil); err != nil {
		return fmt.Errorf("create stream %q: %w", stream, err)
	}
	s.recorded.Rows, s.recorded.Truncated = 0, false
	return nil
}

// Write appends one page of rows.
func (s *RecordSink) Write(ctx context.Context, rows []query.Row) error {
	if len(rows) == 0 {
		return nil
	}
	if _, err := s.results.Backend.Append(ctx, s.recorded.Stream, s.recorded.Kind, rows); err != nil {
		return fmt.Errorf("record rows %d-%d: %w", s.recorded.Rows, s.recorded.Rows+int64(len(rows))-1, err)
	}
	s.recorded.Rows += int64(len(rows))
	return nil
}

// Close notes whether the provider capped its read.
func (s *RecordSink) Close(_ context.Context, truncated bool) error {
	s.recorded.Truncated = truncated
	return nil
}

// Recorded is what the sink wrote so far.
func (s *RecordSink) Recorded() Recorded { return s.recorded }

// PresentedColumns are the presentation of a profile's columns that the
// profile serving their recorded rows can honour: name, type, label, kind,
// format, unit, width, hidden and style, and the controls of each filter
// (kind, options, lookup, multi, limit, disabled).
//
// How the source computed a value (CEL, JSONPath, Source) is not carried: the
// recorded column already holds the value. Nor is how a filter addressed the
// source backend (field, nested, where, array): the recorded column is the
// field, so its filter is inferred from its recorded type. A filter declaring
// nothing beyond that addressing is no filter.
func PresentedColumns(columns []query.ColumnDef) []query.ColumnDef {
	presented := make([]query.ColumnDef, len(columns))
	for i, column := range columns {
		presented[i] = query.ColumnDef{Name: column.Name, Type: column.Type, Label: column.Label, Kind: column.Kind,
			Format: column.Format, Unit: column.Unit, Width: column.Width, Hidden: column.Hidden, Style: column.Style}
		if column.Filter == nil {
			continue
		}
		filter := query.ColumnFilterDef{Kind: column.Filter.Kind, Options: column.Filter.Options, Lookup: column.Filter.Lookup,
			Multi: column.Filter.Multi, Limit: column.Filter.Limit, Disabled: column.Filter.Disabled}
		if !reflect.ValueOf(filter).IsZero() {
			presented[i].Filter = &filter
		}
	}
	return presented
}

// declaredColumns are the columns a recorded kind declares: each profile
// column's name and type, an untyped one stored as the string a profile shows
// it as, and `value` for a profile that declares none, since a kind declares
// at least one. Everything else on a profile column is presentation.
func declaredColumns(columns []query.ColumnDef) []query.ColumnDef {
	if len(columns) == 0 {
		return []query.ColumnDef{{Name: "value", Type: query.ColumnTypeString}}
	}
	declared := make([]query.ColumnDef, len(columns))
	for i, column := range columns {
		declared[i] = query.ColumnDef{Name: column.Name, Type: column.Type}
		if declared[i].Type == "" {
			declared[i].Type = query.ColumnTypeString
		}
	}
	return declared
}
