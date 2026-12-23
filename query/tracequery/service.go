package tracequery

import (
	"context"
	"fmt"
	"time"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
)

const (
	maxSpans = 100000
	// maxSearchSpans is the most spans an OpenSearch search reads to list
	// traces, few enough to answer within handlerTimeout.
	maxSearchSpans = 5000
	// maxCandidateTraces is the most matching traces one search names.
	maxCandidateTraces = 10000
	// maxServices is the most services a search offers as filters.
	maxServices = 1000
	// traceSlack is how far outside a search's window the spans of its traces
	// are read. Spans are indexed by day, so an open read would search every
	// day kept for traces that ran within this one.
	traceSlack = 24 * time.Hour
)

func (s Service) Sources() ([]Source, error) {
	if s.Connections == nil {
		return nil, fmt.Errorf("trace source catalog is not configured")
	}
	result := []Source{{ID: "records", Name: "Recorded traces", Type: "records"}}
	connections, err := s.Connections.ListConnections()
	if err != nil {
		return nil, err
	}
	for _, c := range connections {
		if c.Type == models.ConnectionTypeOpenTelemetry || c.Type == models.ConnectionTypeOpenSearch {
			name := c.Name
			if c.Namespace != "" {
				name = c.Namespace + "/" + name
			}
			result = append(result, Source{ID: c.ID.String(), Name: name, Type: c.Type})
		}
	}
	return result, nil
}

func (s Service) Search(ctx context.Context, r Request) (SearchResult, error) {
	if err := r.validate(); err != nil {
		return SearchResult{}, err
	}
	var err error
	r, err = r.window(time.Now())
	if err != nil {
		return SearchResult{}, err
	}
	if s.Summaries != nil && s.Read == nil {
		return SearchResult{}, fmt.Errorf("summaries need a host Read to load spans by ID")
	}
	if s.Read == nil {
		source, err := s.source(ctx, r)
		if err != nil {
			return SearchResult{}, err
		}
		return source.search(r)
	}
	if s.Summaries != nil {
		return s.searchHostSummaries(ctx, r)
	}
	spans, err := s.ReadSpans(ctx, r, ReadOptions{Traces: true})
	if err != nil {
		return SearchResult{}, err
	}
	return Search(spans, r)
}

func (s Service) Trace(ctx context.Context, r Request, id string) (Detail, error) {
	if id == "" {
		return Detail{}, fmt.Errorf("trace ID is required")
	}
	if err := r.validate(); err != nil {
		return Detail{}, err
	}
	r.TraceID = id
	r.From, r.Until = "", ""
	spans, err := s.ReadSpans(ctx, r, ReadOptions{IDs: []string{id}, OTLP: true})
	if err != nil {
		return Detail{}, err
	}
	return Trace(spans, id)
}

// source is the span profile r is searched in: the host's, or one over the
// connection r names.
func (s Service) source(ctx context.Context, r Request) (profileSource, error) {
	if r.Source == "" {
		return profileSource{}, fmt.Errorf("source is required")
	}
	if s.Profile != nil {
		queryContext, profile, err := s.Profile(ctx, r)
		if err != nil {
			return profileSource{}, err
		}
		return newProfileSource(queryContext, profile)
	}
	if s.Connections == nil {
		return profileSource{}, fmt.Errorf("trace source catalog is not configured")
	}
	c, err := s.Connections.ResolveConnection(dbcontext.NewContext(ctx), r.Source)
	if err != nil {
		return profileSource{}, err
	}
	if c == nil {
		return profileSource{}, fmt.Errorf("source connection %q not found", r.Source)
	}
	profile, err := ConnectionProfile(c, r)
	if err != nil {
		return profileSource{}, err
	}
	return newProfileSource(s.Connections.Attach(dbcontext.NewContext(ctx)), profile)
}

// ReadSpans reads the spans o selects, without assembling a search. Without a
// host Read, only o.IDs reads are supported.
func (s Service) ReadSpans(ctx context.Context, r Request, o ReadOptions) ([]Span, error) {
	if err := o.validate(); err != nil {
		return nil, err
	}
	if s.Read != nil {
		return s.Read(ctx, r, o)
	}
	if o.Traces {
		return nil, fmt.Errorf("reading whole traces by window requires a host Read")
	}
	source, err := s.source(ctx, r)
	if err != nil {
		return nil, err
	}
	for _, id := range o.IDs {
		held, err := source.holds(id)
		if err != nil {
			return nil, err
		}
		if !held {
			return nil, fmt.Errorf("%w: %s", ErrTraceNotFound, id)
		}
	}
	return source.spans(o.IDs, r.From, r.Until)
}

func (r Request) window(now time.Time) (Request, error) {
	until := now.UTC()
	var err error
	if r.Until != "" {
		until, err = time.Parse(time.RFC3339Nano, r.Until)
		if err != nil {
			return r, fmt.Errorf("until: %w", err)
		}
	}
	lookback := r.Lookback
	if lookback == "" {
		lookback = "1h"
	}
	d, err := time.ParseDuration(lookback)
	if err != nil || d <= 0 {
		return r, fmt.Errorf("lookback must be a positive duration")
	}
	from := until.Add(-d)
	if r.From != "" {
		from, err = time.Parse(time.RFC3339Nano, r.From)
		if err != nil {
			return r, fmt.Errorf("from: %w", err)
		}
	}
	if !from.Before(until) {
		return r, fmt.Errorf("from must precede until")
	}
	r.From, r.Until = from.UTC().Format(time.RFC3339Nano), until.UTC().Format(time.RFC3339Nano)
	return r, nil
}
