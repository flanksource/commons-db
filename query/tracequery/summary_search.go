package tracequery

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// attributeChunk bounds the traces whose spans one read loads for the any-span attribute filter.
const attributeChunk = 5000

// filterAttributes keeps the traces whose spans pass the attribute filter,
// loading those spans only when the filter is set. A positive spanLimit caps
// the spans loaded: candidates are checked newest first, by their summaries'
// span counts, and the filter stops before the trace that would pass the
// limit, reporting how far it got; zero loads every candidate's spans.
func (r Request) filterAttributes(candidates []TraceSummary, load spanLoader, spanLimit int) ([]TraceSummary, *Truncation, error) {
	if len(r.Attributes) == 0 {
		return candidates, nil, nil
	}
	candidates = slices.Clone(candidates)
	slices.SortFunc(candidates, func(a, b TraceSummary) int {
		if order := b.StartedAt.Compare(a.StartedAt); order != 0 {
			return order
		}
		return strings.Compare(a.TraceID, b.TraceID)
	})
	checked, spans := len(candidates), 0
	for index, trace := range candidates {
		if spanLimit > 0 && spans+trace.SpanCount > spanLimit {
			checked = index
			break
		}
		spans += trace.SpanCount
	}
	kept := []TraceSummary{}
	for chunk := range slices.Chunk(candidates[:checked], attributeChunk) {
		passed, err := r.Attributes.keepPassing(chunk, load)
		if err != nil {
			return nil, nil, err
		}
		kept = append(kept, passed...)
	}
	if checked == len(candidates) {
		return kept, nil, nil
	}
	return kept, &Truncation{SpanLimit: spanLimit, CheckedTraces: checked, CandidateTraces: len(candidates)}, nil
}

// keepPassing loads the spans of one chunk of traces and keeps those passing the attribute filter.
func (m Modes) keepPassing(chunk []TraceSummary, load spanLoader) ([]TraceSummary, error) {
	ids := make([]string, len(chunk))
	for i, trace := range chunk {
		ids[i] = trace.TraceID
	}
	loaded, err := load(ids)
	if err != nil {
		return nil, err
	}
	kept := []TraceSummary{}
	for _, trace := range chunk {
		spans := loaded[trace.TraceID]
		if len(spans) == 0 {
			return nil, fmt.Errorf("trace %q has a summary but no spans to check its attributes against", trace.TraceID)
		}
		if m.passAttributes(spans) {
			kept = append(kept, trace)
		}
	}
	return kept, nil
}

// searchHostSummaries runs a search over the host's trace summaries, reading spans by ID only for the attribute filter.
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
