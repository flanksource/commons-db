package tracequery

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// filterChunk bounds the traces whose spans one read loads for the span filters.
const filterChunk = 5000

// spanLoader returns the spans of the traces ids, keyed by trace ID.
type spanLoader func(ids []string) (map[string][]Span, error)

// searchSummaries is a search over the summaries of the traces with a span in
// r's window, shared by the in-memory and the summary-backed search. It loads
// spans only when r filters on them.
func searchSummaries(summaries []TraceSummary, r Request, load spanLoader) (SearchResult, error) {
	result := SearchResult{Traces: []Summary{}}
	if err := r.validate(); err != nil {
		return result, err
	}
	candidates := slices.DeleteFunc(slices.Clone(summaries), func(trace TraceSummary) bool { return trace.SpanCount < r.MinSpans })
	slices.SortFunc(candidates, func(a, b TraceSummary) int { return newestFirst(a.Summary(), b.Summary()) })
	var err error
	if candidates, err = r.keepPassing(candidates, load); err != nil {
		return result, err
	}
	result.Total = len(candidates)
	end := min(r.limit(), len(candidates))
	if r.all {
		end = len(candidates)
	}
	for _, trace := range candidates[:end] {
		result.Traces = append(result.Traces, trace.Summary())
	}
	return result, nil
}

func newestFirst(a, b Summary) int {
	if order := b.StartedAt.Compare(a.StartedAt); order != 0 {
		return order
	}
	return strings.Compare(a.TraceID, b.TraceID)
}

// keepPassing keeps the traces whose spans pass r's filters, loading those
// spans only when it has any.
func (r Request) keepPassing(candidates []TraceSummary, load spanLoader) ([]TraceSummary, error) {
	if len(r.filters()) == 0 {
		return candidates, nil
	}
	kept := []TraceSummary{}
	for chunk := range slices.Chunk(candidates, filterChunk) {
		ids := make([]string, len(chunk))
		for i, trace := range chunk {
			ids[i] = trace.TraceID
		}
		loaded, err := load(ids)
		if err != nil {
			return nil, err
		}
		for _, trace := range chunk {
			spans := loaded[trace.TraceID]
			if len(spans) == 0 {
				return nil, fmt.Errorf("trace %q has a summary but no spans to check the filters against", trace.TraceID)
			}
			if r.passes(spans) {
				kept = append(kept, trace)
			}
		}
	}
	return kept, nil
}

// searchHostSummaries runs a search over the host's trace summaries, reading spans by ID only for the span filters.
func (s Service) searchHostSummaries(ctx context.Context, r Request) (SearchResult, error) {
	summaries, err := s.Summaries(ctx, r)
	if err != nil {
		return SearchResult{}, err
	}
	return searchSummaries(summaries, r, func(ids []string) (map[string][]Span, error) {
		spans, err := s.ReadSpans(ctx, r, ReadOptions{IDs: ids})
		if err != nil {
			return nil, err
		}
		return groups(spans)
	})
}
