package tracequery

import (
	"fmt"
	"maps"
	"slices"
	"time"
)

// conversationKey is the OpenTelemetry GenAI attribute naming the session a span runs in.
const conversationKey = "gen_ai.conversation.id"

// maxAttributeValueLength is the longest attribute value a summary keeps.
const maxAttributeValueLength = 100

// RootState is what choosing a trace's root incrementally needs: the root is
// the parentless span, else the earliest, and the lowest span ID breaks a tie.
type RootState struct {
	SpanID     string    `json:"spanId"`
	Parentless bool      `json:"parentless"`
	StartedAt  time.Time `json:"startedAt"`
	// Session is the root's own gen_ai.conversation.id.
	Session string `json:"session,omitempty"`
}

// SessionClaim is the earliest span naming an AI conversation, which names the
// trace's session when its root does not.
type SessionClaim struct {
	ID        string    `json:"id,omitempty"`
	SpanID    string    `json:"spanId,omitempty"`
	StartedAt time.Time `json:"startedAt,omitempty"`
}

// TraceSummary is everything a search and its facets need from one trace.
// Merging spans or other summaries of the trace yields the same summary in any
// order, which lets a store keep it up to date as spans arrive and a host merge
// the partial summaries of several stores.
type TraceSummary struct {
	TraceID   string    `json:"traceId" filter:"exact"`
	Operation string    `json:"operation"`
	Service   string    `json:"service"`
	StartedAt time.Time `json:"startedAt"`
	EndedAt   time.Time `json:"endedAt"`
	SpanCount int       `json:"spanCount"`
	Errors    int       `json:"errors"`
	Services  []string  `json:"services"`
	Session   string    `json:"session,omitempty"`
	// RootAttributes are the root span's scalar span and resource attributes as text, which the facets count.
	RootAttributes map[string]string `json:"rootAttributes,omitempty"`
	// RootScope, RootTags and RootProcessTags are the root span's
	// instrumentation scope, scalar span attributes and scalar resource
	// attributes, as text, which a search lists.
	RootScope       string            `json:"rootScope,omitempty"`
	RootTags        map[string]string `json:"rootTags,omitempty"`
	RootProcessTags map[string]string `json:"rootProcessTags,omitempty"`
	Root            RootState         `json:"root"`
	FirstSession    SessionClaim      `json:"firstSession"`
	// rootSource holds the root span's raw attributes while a merge is in
	// flight, so RootAttributes is formatted once, for the final root.
	rootSource rootSource
}

type rootSource struct {
	pending              bool
	attributes, resource map[string]any
}

// Summary is the summary a search lists.
func (t TraceSummary) Summary() Summary {
	return Summary{TraceID: t.TraceID, Operation: t.Operation, Service: t.Service, StartedAt: t.StartedAt,
		DurationMs: float64(t.EndedAt.Sub(t.StartedAt)) / float64(time.Millisecond), SpanCount: t.SpanCount, Errors: t.Errors,
		Services: slices.Clone(t.Services), Session: t.Session, Scope: t.RootScope, Tags: maps.Clone(t.RootTags), ProcessTags: maps.Clone(t.RootProcessTags)}
}

func (t TraceSummary) empty() bool { return t.SpanCount == 0 }

// MergeSummary folds spans of one trace into existing. Merging a span twice
// counts it twice: callers merge each span once, as Search does by grouping
// deduplicated spans and a writer does by merging only the spans it stores.
func MergeSummary(existing TraceSummary, spans ...Span) TraceSummary {
	for _, span := range spans {
		existing = mergeSummaries(existing, summaryOf(span))
	}
	return existing.withRootAttributes()
}

// SummarizeSpans is the summary of each trace spans hold, as Search builds it:
// an identical duplicate span counts once and a conflicting one is an error.
func SummarizeSpans(spans []Span) (map[string]TraceSummary, error) {
	grouped, err := groups(spans)
	if err != nil {
		return nil, err
	}
	result := make(map[string]TraceSummary, len(grouped))
	for id, trace := range grouped {
		result[id] = MergeSummary(TraceSummary{}, trace...)
	}
	return result, nil
}

// MergeSummaries combines two summaries of disjoint spans of one trace.
func MergeSummaries(a, b TraceSummary) TraceSummary {
	return mergeSummaries(a, b).withRootAttributes()
}

// withRootAttributes formats the pending root's attributes, once.
func (t TraceSummary) withRootAttributes() TraceSummary {
	if t.rootSource.pending {
		t.RootTags, t.RootProcessTags = scalarText(t.rootSource.attributes), scalarText(t.rootSource.resource)
		t.RootAttributes = map[string]string{}
		maps.Copy(t.RootAttributes, t.RootProcessTags)
		maps.Copy(t.RootAttributes, t.RootTags)
		t.rootSource = rootSource{}
	}
	return t
}

func mergeSummaries(a, b TraceSummary) TraceSummary {
	if a.empty() {
		return b
	}
	if b.empty() {
		return a
	}
	if a.TraceID != b.TraceID {
		panic(fmt.Sprintf("merging summaries of different traces %q and %q", a.TraceID, b.TraceID))
	}
	winner := a
	if rootBefore(b.Root, a.Root) {
		winner = b
	}
	result := TraceSummary{TraceID: a.TraceID, Operation: winner.Operation, Service: winner.Service, RootAttributes: winner.RootAttributes, rootSource: winner.rootSource, Root: winner.Root,
		RootScope: winner.RootScope, RootTags: winner.RootTags, RootProcessTags: winner.RootProcessTags,
		StartedAt: earlier(a.StartedAt, b.StartedAt), EndedAt: later(a.EndedAt, b.EndedAt), SpanCount: a.SpanCount + b.SpanCount, Errors: a.Errors + b.Errors,
		Services: slices.Compact(slices.Sorted(slices.Values(slices.Concat(a.Services, b.Services)))), FirstSession: firstClaim(a.FirstSession, b.FirstSession)}
	result.Session = result.Root.Session
	if result.Session == "" {
		result.Session = result.FirstSession.ID
	}
	return result
}

func summaryOf(span Span) TraceSummary {
	session, _ := span.Attributes[conversationKey].(string)
	result := TraceSummary{TraceID: span.TraceID, Operation: span.Operation, Service: span.Service, StartedAt: span.StartedAt,
		EndedAt: span.StartedAt.Add(time.Duration(span.DurationMs * float64(time.Millisecond))), SpanCount: 1, Services: []string{span.Service}, RootScope: span.Scope,
		rootSource: rootSource{pending: true, attributes: span.Attributes, resource: span.Resource}, Session: session,
		Root: RootState{SpanID: span.SpanID, Parentless: span.ParentID == "", StartedAt: span.StartedAt, Session: session}}
	if isError(span.Status) {
		result.Errors = 1
	}
	if session != "" {
		result.FirstSession = SessionClaim{ID: session, SpanID: span.SpanID, StartedAt: span.StartedAt}
	}
	return result
}

// scalarText is the scalar values of attributes as text, skipping values longer than a facet keeps; nil when none is left.
func scalarText(attributes map[string]any) map[string]string {
	var result map[string]string
	for key, value := range attributes {
		switch value.(type) {
		case string, bool, int, int32, int64, uint64, float32, float64:
		default:
			continue
		}
		if text := fmt.Sprint(value); len(text) <= maxAttributeValueLength {
			if result == nil {
				result = map[string]string{}
			}
			result[key] = text
		}
	}
	return result
}

func rootBefore(a, b RootState) bool {
	if a.Parentless != b.Parentless {
		return a.Parentless
	}
	if !a.StartedAt.Equal(b.StartedAt) {
		return a.StartedAt.Before(b.StartedAt)
	}
	return a.SpanID < b.SpanID
}

func firstClaim(a, b SessionClaim) SessionClaim {
	switch {
	case a.ID == "":
		return b
	case b.ID == "":
		return a
	case !a.StartedAt.Equal(b.StartedAt):
		if a.StartedAt.Before(b.StartedAt) {
			return a
		}
		return b
	case a.SpanID <= b.SpanID:
		return a
	}
	return b
}

func earlier(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
