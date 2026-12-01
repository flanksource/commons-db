package tracequery

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// This file keeps the span-based search as it was before summaries (git HEAD
// query/tracequery/search.go and facets.go), as an oracle the summary-based
// search is compared against. Its root and session choices are order
// dependent on ties, so the fixtures compared against it must not tie.

func oldSummarize(spans []Span) (Summary, Span) {
	first := spans[0]
	start, end := first.StartedAt, first.StartedAt
	root := first
	services := map[string]bool{}
	errors := 0
	for _, span := range spans {
		if span.StartedAt.Before(start) {
			start = span.StartedAt
		}
		if finish := span.StartedAt.Add(time.Duration(span.DurationMs * float64(time.Millisecond))); finish.After(end) {
			end = finish
		}
		if span.ParentID == "" && root.ParentID != "" {
			root = span
		} else if (span.ParentID == "" || root.ParentID != "") && span.StartedAt.Before(root.StartedAt) {
			root = span
		}
		services[span.Service] = true
		if isError(span.Status) {
			errors++
		}
	}
	result := Summary{TraceID: first.TraceID, Service: root.Service, Operation: root.Operation, StartedAt: start, DurationMs: float64(end.Sub(start)) / float64(time.Millisecond), SpanCount: len(spans), Errors: errors, Services: []string{}, Session: oldSession(spans, root),
		Scope: root.Scope, Tags: oldTags(root.Attributes), ProcessTags: oldTags(root.Resource)}
	for service := range services {
		result.Services = append(result.Services, service)
	}
	slices.Sort(result.Services)
	return result, root
}

// oldTags are the string, bool and numeric attributes short enough to facet, as text; nil when none is.
func oldTags(attributes map[string]any) map[string]string {
	var tags map[string]string
	for key, value := range attributes {
		text := ""
		switch typed := value.(type) {
		case string:
			text = typed
		case bool, int, int32, int64, uint64, float32, float64:
			text = fmt.Sprint(typed)
		default:
			continue
		}
		if len(text) > maxAttributeValueLength {
			continue
		}
		if tags == nil {
			tags = map[string]string{}
		}
		tags[key] = text
	}
	return tags
}

// oldSession is the root's conversation, else the earliest span's naming one.
func oldSession(spans []Span, root Span) string {
	if session, _ := root.Attributes[conversationKey].(string); session != "" {
		return session
	}
	var earliest *Span
	for i, span := range spans {
		if session, _ := span.Attributes[conversationKey].(string); session != "" && (earliest == nil || span.StartedAt.Before(earliest.StartedAt)) {
			earliest = &spans[i]
		}
	}
	if earliest == nil {
		return ""
	}
	return earliest.Attributes[conversationKey].(string)
}

type oldFacets struct {
	byOperation map[string][]Summary
	byAttribute map[string]int
}

func (f *oldFacets) add(summary Summary, root Span) {
	f.byOperation[summary.Operation] = append(f.byOperation[summary.Operation], summary)
	seen := map[string]bool{}
	for _, values := range []map[string]any{root.Attributes, root.Resource} {
		for key, value := range values {
			switch value.(type) {
			case string, bool, int, int32, int64, uint64, float32, float64:
			default:
				continue
			}
			text := fmt.Sprint(value)
			if len(text) > maxAttributeValueLength || seen[key] {
				continue
			}
			seen[key] = true
			f.byAttribute[key+"="+text]++
		}
	}
}

func (f *oldFacets) result() ([]OperationStats, []AttributeCount) {
	return (&facets{byOperation: f.byOperation, byAttribute: f.byAttribute}).operations(), (&facets{byOperation: f.byOperation, byAttribute: f.byAttribute}).attributes()
}

func oldPasses(r Request, summary Summary, spans []Span, min, max float64) bool {
	return summary.DurationMs >= min && (r.MaxDuration == "" || summary.DurationMs <= max) &&
		r.Services.pass(func(service string) bool { return slices.Contains(summary.Services, service) }) &&
		r.Statuses.pass(func(status string) bool { return (status == "error") == (summary.Errors > 0) }) &&
		r.Attributes.passAttributes(spans)
}

// oldSearch is the span-based search: group, summarize every trace with a span
// in the window, filter, facet, order and page.
func oldSearch(spans []Span, r Request) (SearchResult, error) {
	result := emptyResult()
	if err := r.validate(); err != nil {
		return result, err
	}
	grouped, err := groups(spans)
	if err != nil {
		return result, err
	}
	minMs, _ := duration(r.MinDuration)
	maxMs, _ := duration(r.MaxDuration)
	services := map[string]bool{}
	facets := &oldFacets{byOperation: map[string][]Summary{}, byAttribute: map[string]int{}}
	for _, trace := range grouped {
		if !slices.ContainsFunc(trace, func(span Span) bool { return InWindow(span, r) }) {
			continue
		}
		summary, root := oldSummarize(trace)
		for _, service := range summary.Services {
			services[service] = true
		}
		if !oldPasses(r, summary, trace, minMs, maxMs) {
			continue
		}
		facets.add(summary, root)
		if summary.SpanCount >= r.MinSpans && r.Operations.pass(func(operation string) bool { return operation == summary.Operation }) {
			result.Traces = append(result.Traces, summary)
		}
	}
	result.RootOperations, result.Attributes = facets.result()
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
