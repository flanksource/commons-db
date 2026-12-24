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
// spans only when r filters on them, at most spanLimit of them when positive.
func searchSummaries(summaries []TraceSummary, r Request, load spanLoader, spanLimit int) (SearchResult, error) {
	result := SearchResult{Traces: []Summary{}}
	if err := r.validate(); err != nil {
		return result, err
	}
	candidates := slices.DeleteFunc(slices.Clone(summaries), func(trace TraceSummary) bool { return trace.SpanCount < r.MinSpans })
	slices.SortFunc(candidates, func(a, b TraceSummary) int { return newestFirst(a.Summary(), b.Summary()) })
	var err error
	if candidates, result.Truncated, err = r.keepPassing(candidates, load, spanLimit); err != nil {
		return result, err
	}
	result.Total, result.TotalIsMinimum = len(candidates), result.Truncated != nil
	start := min(r.Offset, len(candidates))
	for _, trace := range candidates[start:min(start+r.limit(), len(candidates))] {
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
// spans only when it has any. A positive spanLimit caps the spans loaded, by
// the summaries' counts: the filters stop before the trace that would pass it,
// reporting how far they got. Zero loads every candidate's.
func (r Request) keepPassing(candidates []TraceSummary, load spanLoader, spanLimit int) ([]TraceSummary, *Truncation, error) {
	if len(r.filters()) == 0 {
		return candidates, nil, nil
	}
	checked, spans := len(candidates), 0
	for index, trace := range candidates {
		if spanLimit > 0 && spans+trace.SpanCount > spanLimit {
			checked = index
			break
		}
		spans += trace.SpanCount
	}
	kept := []TraceSummary{}
	for chunk := range slices.Chunk(candidates[:checked], filterChunk) {
		ids := make([]string, len(chunk))
		for i, trace := range chunk {
			ids[i] = trace.TraceID
		}
		loaded, err := load(ids)
		if err != nil {
			return nil, nil, err
		}
		for _, trace := range chunk {
			spans := loaded[trace.TraceID]
			if len(spans) == 0 {
				return nil, nil, fmt.Errorf("trace %q has a summary but no spans to check the filters against", trace.TraceID)
			}
			if r.passes(spans) {
				kept = append(kept, trace)
			}
		}
	}
	if checked == len(candidates) {
		return kept, nil, nil
	}
	return kept, &Truncation{SpanLimit: spanLimit, CheckedTraces: checked, CandidateTraces: len(candidates)}, nil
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
	}, maxSpans)
}
