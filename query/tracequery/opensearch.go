package tracequery

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"time"

	"golang.org/x/sync/errgroup"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/logs/opensearch"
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
	// firstBatch and nextBatch are how many traces are checked at a time for
	// what OpenSearch cannot ask of a trace in one request.
	firstBatch = 1000
	nextBatch  = 5000
	// batchPatience is when a search stops checking further batches, leaving
	// the rest of handlerTimeout to read the traces it found.
	batchPatience = 10 * time.Second
	// countPatience is how long a count of every match may take. Over a wide
	// window it takes far longer than finding a page of them.
	countPatience = 2 * time.Second
	// uncounted is the count of what took longer.
	uncounted = math.MaxInt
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

// found are the traces of one page, newest first, and how many match in all.
type found struct {
	ids       []string
	total     int
	atLeast   bool
	truncated *Truncation
}

// search is a page of the traces with a span in r's window for each of r's
// filters, newest matching span first. Only the spans of those traces are read,
// whole traces up to traceSlack outside the window.
func (s profileSource) search(r Request) (SearchResult, error) {
	from, until, err := r.around(traceSlack)
	if err != nil {
		return SearchResult{}, err
	}
	conditions := []*esdsl.Condition{}
	for _, filter := range r.filters() {
		condition, err := filter.condition(s.definition)
		if err != nil {
			return SearchResult{}, err
		}
		conditions = append(conditions, s.ofTrace(r, condition))
	}
	if len(conditions) == 0 {
		conditions = append(conditions, s.ofTrace(r, nil))
	}
	var page found
	if len(conditions) == 1 && r.MinSpans <= 1 {
		page, err = s.page(r, conditions[0])
	} else {
		page, err = s.batches(r, conditions, from, until)
	}
	if err != nil {
		return SearchResult{}, err
	}
	result := SearchResult{Traces: []Summary{}, Total: page.total, TotalIsMinimum: page.atLeast, Truncated: page.truncated}
	if len(page.ids) == 0 {
		return result, nil
	}
	spans, err := s.spans(page.ids, from, until, maxPageSpans)
	if errors.Is(err, errSpanLimit) {
		var fitting []string
		if fitting, err = s.fitting(page.ids, from, until); err == nil {
			result.Truncated = &Truncation{SpanLimit: maxPageSpans, CheckedTraces: len(fitting), CandidateTraces: len(page.ids)}
			spans, err = s.spans(fitting, from, until, maxSpans)
		}
	}
	if err != nil {
		return SearchResult{}, err
	}
	summaries, err := SummarizeSpans(spans)
	if err != nil {
		return SearchResult{}, err
	}
	for _, summary := range summaries {
		result.Traces = append(result.Traces, summary.Summary())
	}
	// The order the page was found in, by newest matching span: any other would
	// change which trace comes first with the size of the page.
	slices.SortFunc(result.Traces, func(a, b Summary) int {
		return slices.Index(page.ids, a.TraceID) - slices.Index(page.ids, b.TraceID)
	})
	return result, nil
}

// ofTrace narrows condition to the one trace r names, if it does.
func (s profileSource) ofTrace(r Request, condition *esdsl.Condition) *esdsl.Condition {
	if r.TraceID == "" {
		return condition
	}
	byID := termsCondition(s.traceIDField, []string{r.TraceID})
	return esdsl.AllOf(&byID, condition)
}

// page is the traces of r's page with a span meeting condition, and how many
// there are: one collapsed search, and a count beside it.
func (s profileSource) page(r Request, condition *esdsl.Condition) (found, error) {
	window := opensearch.MaxResultWindow
	return withinWindow(&window, func() (found, error) { return s.pageWithin(r, condition, window) })
}

// pageWithin is page, reading no further than the first window traces.
func (s profileSource) pageWithin(r Request, condition *esdsl.Condition, window int) (found, error) {
	var page found
	var newest []query.FilterOption
	size := min(r.limit(), window-r.Offset)
	group, ctx := errgroup.WithContext(s.ctx)
	lookups := s
	lookups.ctx = s.ctx.Wrap(ctx)
	group.Go(func() (err error) {
		page.total, err = lookups.count(r, condition)
		return err
	})
	if size > 0 {
		group.Go(func() (err error) {
			newest, err = lookups.newest(r, condition, r.Offset, size)
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return found{}, err
	}
	page.ids = optionValues(newest)
	switch end := r.Offset + len(newest); {
	case len(newest) > 0 && len(newest) < size:
		// The count is an estimate; the last page says exactly.
		page.total = end
	case len(newest) > 0 && page.total == uncounted:
		page.total, page.atLeast = end, true
	case len(newest) > 0:
		page.total = max(page.total, end)
	case size > 0 && (r.Offset == 0 || page.total != uncounted):
		// Past the last trace: there are at most as many as were skipped.
		page.total = min(page.total, r.Offset)
	case page.total == uncounted:
		// An empty page does not say how many of the traces it skipped exist.
		skipped, err := s.newest(r, condition, 0, min(r.Offset, window))
		if err != nil {
			return found{}, err
		}
		page.total, page.atLeast = len(skipped), size <= 0 && len(skipped) == window
	}
	if size < r.limit() && (page.atLeast || page.total > window) {
		page.truncated = &Truncation{CheckedTraces: window, CandidateTraces: page.total}
	}
	return page, nil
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

// count is how many traces have a span in r's window that meets condition, or
// uncounted.
func (s profileSource) count(r Request, condition *esdsl.Condition) (int, error) {
	ctx, cancel := context.WithTimeout(s.ctx, countPatience)
	defer cancel()
	limited := s
	limited.ctx = s.ctx.Wrap(ctx)
	_, total, err := limited.values(spanLookup{
		column: traceColumn, from: r.From, until: r.Until, limit: 1,
		FilterValueScope: query.FilterValueScope{Latest: true, CountOnly: true, Where: condition},
	})
	if err != nil && s.ctx.Err() == nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return uncounted, nil
	}
	return total, err
}

// batches is r's page of the traces that meet every one of conditions with some
// span, and have enough spans. No one request joins the spans of a trace, so
// the traces of the rarest condition are checked against the rest, newest first
// and a batch at a time, until the page is full.
func (s profileSource) batches(r Request, conditions []*esdsl.Condition, from, until string) (found, error) {
	counts := make([]int, len(conditions))
	group, ctx := errgroup.WithContext(s.ctx)
	lookups := s
	lookups.ctx = s.ctx.Wrap(ctx)
	for i, condition := range conditions {
		group.Go(func() (err error) {
			counts[i], err = lookups.count(r, condition)
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return found{}, err
	}
	rarest := slices.Index(counts, slices.Min(counts))
	lead, rest := conditions[rarest], slices.Delete(slices.Clone(conditions), rarest, rarest+1)

	started, size, window, page := time.Now(), firstBatch, opensearch.MaxResultWindow, found{}
	kept, seen, left, offset := []string{}, map[string]bool{}, r, 0
	for exhausted := false; ; size = nextBatch {
		traces, err := withinWindow(&window, func() ([]query.FilterOption, error) {
			if size = min(size, window-offset); size <= 0 {
				return nil, nil
			}
			return s.newest(left, lead, offset, size)
		})
		if err != nil {
			return found{}, err
		}
		exhausted = len(traces) < size
		ids := slices.DeleteFunc(optionValues(traces), func(id string) bool { return seen[id] })
		for _, id := range ids {
			seen[id] = true
		}
		if ids, err = s.meeting(r, ids, rest, from, until); err != nil {
			return found{}, err
		}
		kept = append(kept, ids...)
		if len(traces) > 0 && !exhausted {
			// The next batch starts where this one ended, a millisecond kept for
			// the traces that share it. When they all do, it reads further in.
			next := traces[len(traces)-1].Newest.Add(time.Millisecond)
			if _, end := left.bounds(); next.Before(end) {
				left.Until, offset = next.Format(time.RFC3339Nano), 0
			} else {
				offset += size
			}
		}
		if exhausted || len(kept) >= r.Offset+r.limit() || time.Since(started) > batchPatience || offset >= window {
			page.atLeast = !exhausted
			break
		}
	}
	page.total = len(kept)
	page.ids = kept[min(r.Offset, len(kept)):min(r.Offset+r.limit(), len(kept))]
	if page.atLeast && len(page.ids) < r.limit() {
		page.truncated = &Truncation{CheckedTraces: len(seen), CandidateTraces: len(seen)}
		if counts[rarest] != uncounted {
			page.truncated.CandidateTraces = max(counts[rarest], len(seen))
		}
	}
	return page, nil
}

// meeting is the traces of ids, in order, with a span in r's window for each of
// conditions and at least r.MinSpans spans between from and until.
func (s profileSource) meeting(r Request, ids []string, conditions []*esdsl.Condition, from, until string) ([]string, error) {
	if len(ids) == 0 {
		return ids, nil
	}
	byID := termsCondition(s.traceIDField, ids)
	group, ctx := errgroup.WithContext(s.ctx)
	lookups := s
	lookups.ctx = s.ctx.Wrap(ctx)
	matched := make([]map[string]bool, len(conditions))
	for i, condition := range conditions {
		group.Go(func() error {
			first := 0
			traces, _, err := lookups.values(spanLookup{
				column: traceColumn, from: r.From, until: r.Until, limit: len(ids),
				FilterValueScope: query.FilterValueScope{Latest: true, Newest: &first, Where: esdsl.AllOf(&byID, condition)},
			})
			matched[i] = map[string]bool{}
			for _, trace := range traces {
				matched[i][trace.Value] = true
			}
			return err
		})
	}
	var sizes map[string]int
	if r.MinSpans > 1 {
		group.Go(func() (err error) {
			sizes, err = lookups.sizes(ids, from, until)
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(ids), func(id string) bool {
		return r.MinSpans > 1 && sizes[id] < r.MinSpans || slices.ContainsFunc(matched, func(ids map[string]bool) bool { return !ids[id] })
	}), nil
}

// sizes is how many spans each trace of ids has between from and until.
func (s profileSource) sizes(ids []string, from, until string) (map[string]int, error) {
	byID := termsCondition(s.traceIDField, ids)
	traces, _, err := s.values(spanLookup{
		column: traceColumn, from: from, until: until, limit: len(ids), wholeTraces: true,
		FilterValueScope: query.FilterValueScope{Latest: true, Few: true, Where: &byID},
	})
	sizes := map[string]int{}
	for _, trace := range traces {
		sizes[trace.Value] = int(trace.Count)
	}
	return sizes, err
}

// fitting is the first traces of ids whose spans fit in maxPageSpans; the first
// is always among them.
func (s profileSource) fitting(ids []string, from, until string) ([]string, error) {
	sizes, err := s.sizes(ids, from, until)
	if err != nil {
		return nil, err
	}
	spans := 0
	for i, id := range ids {
		if spans += sizes[id]; i > 0 && spans > maxPageSpans {
			return ids[:i], nil
		}
	}
	return ids, nil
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
