package tracequery

import (
	"context"
	"fmt"
	"slices"
)

// attributeChunk bounds the traces whose spans one read loads for the any-span attribute filter.
const attributeChunk = 5000

// filterAttributes keeps the traces whose spans pass the attribute filter,
// loading those spans only when the filter is set.
func (r Request) filterAttributes(candidates []TraceSummary, load spanLoader) ([]TraceSummary, error) {
	if len(r.Attributes) == 0 {
		return candidates, nil
	}
	kept := []TraceSummary{}
	for chunk := range slices.Chunk(candidates, attributeChunk) {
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
				return nil, fmt.Errorf("trace %q has a summary but no spans to check its attributes against", trace.TraceID)
			}
			if r.Attributes.passAttributes(spans) {
				kept = append(kept, trace)
			}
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
	})
}
