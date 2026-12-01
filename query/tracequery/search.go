package tracequery

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"time"
)

// isError reads the canonical status every span source normalizes to.
func isError(status string) bool { return status == "error" }

func duration(value string) (float64, error) {
	if value == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(value)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("invalid duration %q: expected a nonnegative duration such as 100ms", value)
	}
	return float64(d) / float64(time.Millisecond), nil
}

func (r Request) validate() error {
	min, err := duration(r.MinDuration)
	if err != nil {
		return err
	}
	max, err := duration(r.MaxDuration)
	if err != nil {
		return err
	}
	if r.MaxDuration != "" && max < min {
		return fmt.Errorf("maximum duration must be at least minimum duration")
	}
	if r.Limit < 0 || r.Limit > 1000 {
		return fmt.Errorf("trace limit must be between 1 and 1000")
	}
	if r.MinSpans < 0 {
		return fmt.Errorf("minimum spans must not be negative")
	}
	if r.Offset < 0 {
		return fmt.Errorf("trace offset must not be negative")
	}
	anyValue := func(string) error { return nil }
	if err := errors.Join(r.Services.validate("service", anyValue), r.Operations.validate("operation", anyValue), r.Statuses.validate("status", validStatus), r.Attributes.validate("attribute", validAttribute)); err != nil {
		return err
	}
	if r.Format != "" && r.Format != "flat" && r.Format != "jaeger" {
		return fmt.Errorf("format must be flat or jaeger")
	}
	for _, value := range []string{r.From, r.Until} {
		if value != "" {
			if _, err := time.Parse(time.RFC3339Nano, value); err != nil {
				return fmt.Errorf("invalid timestamp %q: %w", value, err)
			}
		}
	}
	return nil
}

func groups(spans []Span) (map[string][]Span, error) {
	result := map[string][]Span{}
	seen := map[string]Span{}
	for _, span := range spans {
		if span.TraceID == "" || span.SpanID == "" || span.StartedAt.IsZero() || math.IsNaN(span.DurationMs) || math.IsInf(span.DurationMs, 0) || span.DurationMs < 0 || span.DurationMs >= float64(math.MaxInt64)/float64(time.Millisecond) {
			return nil, fmt.Errorf("invalid span %q in trace %q: identity, start time and a representable nonnegative duration are required", span.SpanID, span.TraceID)
		}
		key := span.TraceID + "/" + span.SpanID
		if old, ok := seen[key]; ok {
			if !reflect.DeepEqual(old, span) {
				return nil, fmt.Errorf("conflicting span %s", key)
			}
			continue
		}
		seen[key] = span
		result[span.TraceID] = append(result[span.TraceID], span)
	}
	return result, nil
}

// InWindow reports whether span starts in the request's window and trace.
func InWindow(span Span, r Request) bool {
	if r.From != "" {
		from, _ := time.Parse(time.RFC3339Nano, r.From)
		if span.StartedAt.Before(from) {
			return false
		}
	}
	if r.Until != "" {
		until, _ := time.Parse(time.RFC3339Nano, r.Until)
		if !span.StartedAt.Before(until) {
			return false
		}
	}
	return r.TraceID == "" || r.TraceID == span.TraceID
}

// passes reports whether a trace passes every filter but the root operation,
// span-count and any-span attribute ones, which the root operation counts leave
// out or need the trace's spans.
func (r Request) passes(summary Summary, min, max float64) bool {
	return summary.DurationMs >= min && (r.MaxDuration == "" || summary.DurationMs <= max) &&
		r.Services.pass(func(service string) bool { return slices.Contains(summary.Services, service) }) &&
		r.Statuses.pass(func(status string) bool { return (status == "error") == (summary.Errors > 0) })
}

// Search filters whole traces with a span in the window: by their duration,
// services, status, any span's attributes, root operation and span count.
func Search(spans []Span, r Request) (SearchResult, error) {
	if err := r.validate(); err != nil {
		return emptyResult(), err
	}
	grouped, err := groups(spans)
	if err != nil {
		return emptyResult(), err
	}
	summaries := []TraceSummary{}
	for _, trace := range grouped {
		if slices.ContainsFunc(trace, func(span Span) bool { return InWindow(span, r) }) {
			summaries = append(summaries, MergeSummary(TraceSummary{}, trace...))
		}
	}
	// The spans are already in memory, so the attribute filter checks them all.
	return searchSummaries(summaries, r, func(ids []string) (map[string][]Span, error) {
		result := map[string][]Span{}
		for _, id := range ids {
			result[id] = grouped[id]
		}
		return result, nil
	}, 0)
}

func emptyResult() SearchResult {
	return SearchResult{Traces: []Summary{}, Services: []string{}, RootOperations: []OperationStats{}, Attributes: []AttributeCount{}}
}

// spanLoader returns the spans of the traces ids, keyed by trace ID.
type spanLoader func(ids []string) (map[string][]Span, error)

// searchSummaries is a search over the summaries of the traces with a span in
// r's window, shared by the in-memory and the summary-backed search. It loads
// spans only for the any-span attribute filter, at most spanLimit of them when
// positive (see filterAttributes).
func searchSummaries(summaries []TraceSummary, r Request, load spanLoader, spanLimit int) (SearchResult, error) {
	result := emptyResult()
	if err := r.validate(); err != nil {
		return result, err
	}
	minMs, _ := duration(r.MinDuration)
	maxMs, _ := duration(r.MaxDuration)
	services := map[string]bool{}
	candidates := []TraceSummary{}
	for _, trace := range summaries {
		for _, service := range trace.Services {
			services[service] = true
		}
		if r.passes(trace.Summary(), minMs, maxMs) {
			candidates = append(candidates, trace)
		}
	}
	candidates, truncated, err := r.filterAttributes(candidates, load, spanLimit)
	if err != nil {
		return result, err
	}
	result.Truncated = truncated
	facets := newFacets()
	for _, trace := range candidates {
		summary := trace.Summary()
		facets.add(trace)
		if summary.SpanCount >= r.MinSpans && r.Operations.pass(func(operation string) bool { return operation == summary.Operation }) {
			result.Traces = append(result.Traces, summary)
		}
	}
	result.RootOperations, result.Attributes = facets.operations(), facets.attributes()
	slices.SortFunc(result.Traces, func(a, b Summary) int {
		if cmp := b.StartedAt.Compare(a.StartedAt); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.TraceID, b.TraceID)
	})
	result.Total = len(result.Traces)
	limit := r.Limit
	if limit == 0 {
		limit = 100
	}
	start := min(r.Offset, len(result.Traces))
	result.Traces = result.Traces[start:min(start+limit, len(result.Traces))]
	for key := range services {
		result.Services = append(result.Services, key)
	}
	slices.Sort(result.Services)
	return result, nil
}

func Trace(spans []Span, id string) (Detail, error) {
	grouped, err := groups(spans)
	if err != nil {
		return Detail{}, err
	}
	selected := grouped[id]
	if len(selected) == 0 {
		return Detail{}, fmt.Errorf("%w: %q", ErrTraceNotFound, id)
	}
	slices.SortFunc(selected, func(a, b Span) int {
		if cmp := a.StartedAt.Compare(b.StartedAt); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.SpanID, b.SpanID)
	})
	parents := map[string]string{}
	for _, span := range selected {
		parents[span.SpanID] = span.ParentID
	}
	missing := map[string]bool{}
	finished := map[string]bool{}
	for _, span := range selected {
		visited := map[string]bool{}
		for id := span.SpanID; id != ""; {
			if finished[id] {
				break
			}
			if visited[id] {
				return Detail{}, fmt.Errorf("parent cycle in trace %s at span %s", span.TraceID, id)
			}
			visited[id] = true
			parent, ok := parents[id]
			if !ok {
				missing[id] = true
				break
			}
			id = parent
		}
		for id := range visited {
			finished[id] = true
		}
	}
	result := Detail{Summary: MergeSummary(TraceSummary{}, selected...).Summary(), Spans: selected, MissingParents: []string{}}
	for id := range missing {
		result.MissingParents = append(result.MissingParents, id)
	}
	slices.Sort(result.MissingParents)
	return result, nil
}
