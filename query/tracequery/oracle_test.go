package tracequery

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// This file keeps the span-based search as it was before summaries (git HEAD
// query/tracequery/search.go), as an oracle the summary-based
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

// oldSearch is the span-based search: group, summarize every trace with a span
// in the window, filter, order and page.
func oldSearch(spans []Span, r Request) (SearchResult, error) {
	result := SearchResult{Traces: []Summary{}}
	if err := r.validate(); err != nil {
		return result, err
	}
	grouped, err := groups(spans)
	if err != nil {
		return result, err
	}
	for _, trace := range grouped {
		inWindow := slices.DeleteFunc(slices.Clone(trace), func(span Span) bool { return !InWindow(span, r) })
		if len(inWindow) == 0 || len(trace) < r.MinSpans {
			continue
		}
		passed := true
		for _, filter := range append([]SpanFilter{r.own()}, r.And...) {
			passed = passed && slices.ContainsFunc(inWindow, filter.matches)
		}
		if passed {
			summary, _ := oldSummarize(trace)
			result.Traces = append(result.Traces, summary)
		}
	}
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
	return result, nil
}
