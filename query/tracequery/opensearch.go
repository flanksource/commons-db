package tracequery

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"strconv"
	"time"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/esdsl"
	"github.com/flanksource/commons-db/query/providers"
)

const (
	// firstSlice is how much of the end of a window is searched first, and
	// sliceGrowth how much further back each next search reaches. Newest first,
	// a page is usually full long before the start of the window.
	firstSlice  = time.Minute
	sliceGrowth = 8
	firstBatch  = 1000
)

// resultWindowRefusal is how OpenSearch refuses a request for more hits than
// the index's max_result_window, which it names.
var resultWindowRefusal = regexp.MustCompile(`Result window is too large, from \+ size must be less than or equal to: \[(\d+)\]`)

// withinWindow is what read returns once it asks for no more hits than the
// index allows. When the index refuses, window becomes what it allows, and read
// runs again.
func withinWindow[T any](window *int, read func() (T, error)) (T, error) {
	for {
		result, err := read()
		if err == nil {
			return result, nil
		}
		refusal := resultWindowRefusal.FindStringSubmatch(err.Error())
		if refusal == nil {
			return result, err
		}
		allowed, parseErr := strconv.Atoi(refusal[1])
		if parseErr != nil || allowed <= 0 || allowed >= *window {
			return result, err
		}
		*window = allowed
	}
}

// errSpanLimit is a read that found more spans than it was allowed.
var errSpanLimit = errors.New("too many spans")

// ofTrace narrows condition to the one trace r names, if it does.
func (s profileSource) ofTrace(r Request, condition *esdsl.Condition) *esdsl.Condition {
	if r.TraceID == "" {
		return condition
	}
	byID := termsCondition(s.traceIDField, []string{r.TraceID})
	return esdsl.AllOf(&byID, condition)
}

// newest is size traces, from offset, with a span in r's window that meets
// condition, by their newest one. It searches the end of the window first: a
// trace found there is newer than any that is not.
func (s profileSource) newest(r Request, condition *esdsl.Condition, offset, size int) ([]query.FilterOption, error) {
	from, until, err := r.around(0)
	if err != nil {
		return nil, err
	}
	start, end := r.bounds()
	for slice := firstSlice; ; slice *= sliceGrowth {
		since, whole := end.Add(-slice).Format(time.RFC3339Nano), !end.Add(-slice).After(start)
		if whole {
			since = from
		}
		traces, _, err := s.values(spanLookup{
			column: traceColumn, from: since, until: until, limit: size,
			FilterValueScope: query.FilterValueScope{Latest: true, Newest: &offset, Where: condition},
		})
		if err != nil || whole || len(traces) == size {
			return traces, err
		}
	}
}

// spans is every span of the traces ids that starts between from and until; an
// empty bound leaves that side open. More than limit of them is an errSpanLimit.
func (s profileSource) spans(ids []string, from, until string, limit int) ([]Span, error) {
	byID := termsCondition(s.traceIDField, ids)
	read := s.read
	read.Options = maps.Clone(read.Options)
	search := *read.Options["search"].(*esdsl.Search)
	search.Query = &byID
	read.Options["search"], read.From, read.To = &search, from, until
	return withinWindow(&read.Batch, func() ([]Span, error) { return readOpenSearch(s.ctx, read, limit) })
}

// around is r's window widened by slack on both sides.
func (r Request) around(slack time.Duration) (string, string, error) {
	from, err := time.Parse(time.RFC3339Nano, r.From)
	if err != nil {
		return "", "", fmt.Errorf("from: %w", err)
	}
	until, err := time.Parse(time.RFC3339Nano, r.Until)
	if err != nil {
		return "", "", fmt.Errorf("until: %w", err)
	}
	return from.Add(-slack).Format(time.RFC3339Nano), until.Add(slack).Format(time.RFC3339Nano), nil
}

// bounds is r's window, which window has set.
func (r Request) bounds() (from, until time.Time) {
	from, _ = time.Parse(time.RFC3339Nano, r.From)
	until, _ = time.Parse(time.RFC3339Nano, r.Until)
	return from, until
}

func optionValues(options []query.FilterOption) []string {
	values := make([]string, len(options))
	for i, option := range options {
		values[i] = option.Value
	}
	return values
}

func readOpenSearch(ctx dbcontext.Context, request providers.OpenTelemetryRead, limit int) ([]Span, error) {
	readCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	spans := []Span{}
	var readErr error
	err := providers.ReadOpenTelemetrySpans(ctx.Wrap(readCtx), request, func(row query.Row) {
		if readErr != nil {
			return
		}
		converted, err := FromRow(row)
		if err != nil {
			readErr = err
			cancel()
			return
		}
		spans = append(spans, converted)
		if len(spans) > limit {
			readErr = fmt.Errorf("%w: OpenSearch read exceeds %d; narrow the time window or index", errSpanLimit, limit)
			cancel()
		}
	})
	if readErr != nil {
		return nil, readErr
	}
	// A read that ctx ends stops without an error, as a follow does, but the
	// spans it got to are not all of them.
	if ctx.Err() != nil {
		return nil, fmt.Errorf("read spans: %w", context.Cause(ctx))
	}
	return spans, err
}
