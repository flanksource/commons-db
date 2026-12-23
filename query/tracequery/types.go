package tracequery

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/flanksource/commons-db/connection/store"
	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/otel/span"
	"github.com/flanksource/commons-db/query"
)

var ErrTraceNotFound = errors.New("trace not found")

type DocumentFormat string

func (DocumentFormat) JSONSchema() map[string]any {
	return map[string]any{"type": "string", "enum": []string{"flat", "jaeger"}}
}

type Span = span.Span

type Request struct {
	Source      string         `json:"source" clicky:"title=Source,required"`
	Run         string         `json:"run,omitempty" clicky:"title=Run,desc=Optional recorded run ID"`
	Index       string         `json:"index,omitempty" clicky:"title=Index,desc=OpenSearch index pattern (default otel-traces-*)"`
	Format      DocumentFormat `json:"format,omitempty" clicky:"title=Document format"`
	Services    Modes          `json:"services,omitempty" clicky:"title=Services,desc=Services a trace's spans run in: each included or excluded"`
	Operations  Modes          `json:"operations,omitempty" clicky:"title=Root operations,desc=A trace's root operation: each included or excluded"`
	Statuses    Modes          `json:"statuses,omitempty" clicky:"title=Statuses,desc=error (a span failed) or ok: each included or excluded"`
	Attributes  Modes          `json:"attributes,omitempty" clicky:"title=Attributes,desc=Span or resource attributes of any span: key, key=value or key=prefix*, each included or excluded"`
	MinSpans    int            `json:"minSpans,omitempty" clicky:"title=Minimum spans,desc=Traces of at least this many spans"`
	TraceID     string         `json:"traceId,omitempty" clicky:"title=Trace ID"`
	Lookback    string         `json:"lookback,omitempty" clicky:"title=Lookback,desc=Duration such as 15m or 24h; used when From is empty"`
	From        string         `json:"from,omitempty" clicky:"title=From,desc=Inclusive RFC3339 timestamp"`
	Until       string         `json:"until,omitempty" clicky:"title=Until,desc=Exclusive RFC3339 timestamp"`
	MinDuration string         `json:"minDuration,omitempty" clicky:"title=Minimum trace duration,desc=Duration such as 100ms or 2s"`
	MaxDuration string         `json:"maxDuration,omitempty" clicky:"title=Maximum trace duration,desc=Duration such as 100ms or 2s"`
	Limit       int            `json:"limit,omitempty" clicky:"title=Trace limit,desc=Maximum traces (1 to 1000); spans of a trace stay together"`
	Offset      int            `json:"offset,omitempty" clicky:"title=Trace offset,desc=Matching traces to skip, newest first, before the limit applies"`
}

type Source struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
}
type Summary struct {
	TraceID    string    `json:"traceId"`
	Operation  string    `json:"operation"`
	Service    string    `json:"service"`
	StartedAt  time.Time `json:"startedAt"`
	DurationMs float64   `json:"durationMs"`
	SpanCount  int       `json:"spanCount"`
	Errors     int       `json:"errors"`
	Services   []string  `json:"services"`
	// Session is the AI conversation the trace belongs to (gen_ai.conversation.id), so one
	// session's agent runs can be grouped; empty for traces outside one.
	Session string `json:"session,omitempty"`
	// Scope is the root span's instrumentation scope; Tags are its scalar span
	// attributes and ProcessTags its scalar resource attributes, as text.
	Scope       string            `json:"scope,omitempty"`
	Tags        map[string]string `json:"tags,omitempty"`
	ProcessTags map[string]string `json:"processTags,omitempty"`
}
type SearchResult struct {
	Traces []Summary `json:"traces"`
	Total  int       `json:"total"`
	// Services are those of the spans in the window and of the traces read.
	Services []string `json:"services"`
	// RootOperations count the traces in the window that pass every filter
	// but the operation and span-count ones, by root operation.
	RootOperations []OperationStats `json:"rootOperations"`
	// Attributes suggest values of those traces' root spans, most frequent first.
	Attributes []AttributeCount `json:"attributes"`
	// Truncated is set when the search stopped at its span limit, so older
	// candidate traces were never checked and the result may miss them.
	Truncated *Truncation `json:"truncated,omitempty"`
}

// Truncation is how far a search got before its span limit.
type Truncation struct {
	// SpanLimit is the most spans loaded for one search.
	SpanLimit int `json:"spanLimit"`
	// CheckedTraces of CandidateTraces, newest first, had their spans checked.
	CheckedTraces   int `json:"checkedTraces"`
	CandidateTraces int `json:"candidateTraces"`
}

// OperationStats are the traces of one root operation.
type OperationStats struct {
	Operation string `json:"operation"`
	Count     int    `json:"count"`
	// SingleSpan is set when every one of them is a single span.
	SingleSpan bool    `json:"singleSpan,omitempty"`
	P50Ms      float64 `json:"p50Ms"`
	P95Ms      float64 `json:"p95Ms"`
}

// AttributeCount is how many traces' root spans carry key=value.
type AttributeCount struct {
	Value string `json:"value"`
	Count int    `json:"count"`
}
type Detail struct {
	Summary        Summary  `json:"summary"`
	Spans          []Span   `json:"spans"`
	MissingParents []string `json:"missingParents"`
}

// Service searches the spans of a profile, of an OpenSearch or opentelemetry
// connection, or those Read returns.
type Service struct {
	Connections *store.Store
	// Profile is the opentelemetry profile a request searches and the context it
	// is read in. Its search and hidden params hold every read to the spans they
	// admit: a trace with none is neither found nor opened.
	Profile func(context.Context, Request) (dbcontext.Context, query.Profile, error)
	// Read replaces the connection read with a host's own spans, which a search
	// then filters in memory. Exactly one of o.Traces or o.IDs is set per call.
	// With o.Traces it returns every span of every trace that has a span
	// starting in r's window, across all of the host's stores; completeness
	// across stores is the host's job. With o.IDs it returns exactly those
	// traces' spans and ignores the window. o.OTLP asks for each span's native
	// OTLP request, which only trace detail uses.
	Read func(ctx context.Context, r Request, o ReadOptions) ([]Span, error)
	// Summaries, when set, makes a search run over one summary per trace instead
	// of reading every span: it returns the summary of every trace, whole across
	// all of the host's stores, with a span starting in r's window (InWindow's
	// meaning, not start/end overlap). Read is then called only with o.IDs, to
	// check the any-span attribute filter against the traces that pass the rest.
	Summaries func(ctx context.Context, r Request) ([]TraceSummary, error)
}

// ReadOptions selects the spans a host's Read returns.
type ReadOptions struct {
	Traces bool
	IDs    []string
	OTLP   bool
}

func (o ReadOptions) validate() error {
	if o.Traces == (len(o.IDs) > 0) {
		return fmt.Errorf("read options must set exactly one of Traces or IDs")
	}
	return nil
}
