package tracequery

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"golang.org/x/sync/errgroup"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/esdsl"
	"github.com/flanksource/commons-db/query/providers"
)

// search is the traces with a span in r's window that meets every included
// service and attribute at once. OpenSearch names them, and only their spans
// are read, whole traces newest first until maxSearchSpans and up to traceSlack
// outside the window. A search that stops there, or that matches more than
// maxCandidateTraces, reports itself truncated.
func (s profileSource) search(r Request) (SearchResult, error) {
	var found, services []query.FilterOption
	var total int
	group, ctx := errgroup.WithContext(s.ctx)
	lookups := s
	lookups.ctx = s.ctx.Wrap(ctx)
	group.Go(func() (err error) {
		found, total, err = lookups.values(spanLookup{
			column: traceColumn, from: r.From, until: r.Until, limit: maxCandidateTraces,
			FilterValueScope: query.FilterValueScope{Latest: true, Where: pushdown(r, s.definition, s.traceIDField)},
		})
		return err
	})
	if _, listable := keywordField(s.definition, serviceColumn); listable {
		group.Go(func() (err error) {
			services, _, err = lookups.values(spanLookup{
				column: serviceColumn, from: r.From, until: r.Until, limit: maxServices,
				FilterValueScope: query.FilterValueScope{Latest: true},
			})
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return SearchResult{}, err
	}
	from, until, err := r.around(traceSlack)
	if err != nil {
		return SearchResult{}, err
	}
	ids, err := s.newest(found, from, until)
	if err != nil {
		return SearchResult{}, err
	}
	spans := []Span{}
	if len(ids) > 0 {
		if spans, err = s.spans(ids, from, until); err != nil {
			return SearchResult{}, err
		}
	}
	result, err := Search(spans, r)
	if err != nil {
		return result, err
	}
	names := map[string]bool{}
	for _, service := range services {
		names[service.Value] = true
	}
	for _, span := range spans {
		names[span.Service] = true
	}
	result.Services = slices.AppendSeq([]string{}, maps.Keys(names))
	slices.Sort(result.Services)
	if len(ids) < total {
		result.Truncated = &Truncation{SpanLimit: maxSearchSpans, CheckedTraces: len(ids), CandidateTraces: total}
	}
	return result, nil
}

// newest is the traces of found, latest first, whose spans fit in one search;
// the first is always among them.
func (s profileSource) newest(found []query.FilterOption, from, until string) ([]string, error) {
	if len(found) == 0 {
		return nil, nil
	}
	// A trace has at least the spans that met the search, so no more than this
	// many can fit, and only their whole sizes are asked for.
	candidates, spans := []string{}, 0
	for _, trace := range found {
		spans += int(trace.Count)
		if len(candidates) > 0 && spans > maxSearchSpans {
			break
		}
		candidates = append(candidates, trace.Value)
	}
	byID := termsCondition(s.traceIDField, candidates)
	whole, _, err := s.values(spanLookup{
		column: traceColumn, from: from, until: until, limit: len(candidates), wholeTraces: true,
		FilterValueScope: query.FilterValueScope{Latest: true, Where: &byID},
	})
	if err != nil {
		return nil, err
	}
	sizes := map[string]int{}
	for _, trace := range whole {
		sizes[trace.Value] = int(trace.Count)
	}
	ids, spans := []string{}, 0
	for _, id := range candidates {
		spans += sizes[id]
		if len(ids) > 0 && spans > maxSearchSpans {
			break
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// spans is every span of the traces ids that starts between from and until; an
// empty bound leaves that side open.
func (s profileSource) spans(ids []string, from, until string) ([]Span, error) {
	byID := termsCondition(s.traceIDField, ids)
	read := s.read
	read.Options = maps.Clone(read.Options)
	search := *read.Options["search"].(*esdsl.Search)
	search.Query = &byID
	read.Options["search"], read.From, read.To = &search, from, until
	return readOpenSearch(s.ctx, read)
}

// around is r's window widened by slack on both sides.
func (r Request) around(slack time.Duration) (string, string, error) {
	from, err := time.Parse(time.RFC3339Nano, r.From)
	if err != nil {
		return "", "", fmt.Errorf("from: %w", err)
	}
	until, err := time.Parse(time.RFC3339Nano, r.Until)
	if err != nil {
		return "", "", fmt.Errorf("until: %w", err)
	}
	return from.Add(-slack).Format(time.RFC3339Nano), until.Add(slack).Format(time.RFC3339Nano), nil
}

func readOpenSearch(ctx dbcontext.Context, request providers.OpenTelemetryRead) ([]Span, error) {
	readCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	spans := []Span{}
	var readErr error
	err := providers.ReadOpenTelemetrySpans(ctx.Wrap(readCtx), request, func(row query.Row) {
		if readErr != nil {
			return
		}
		converted, err := FromRow(row)
		if err != nil {
			readErr = err
			cancel()
			return
		}
		spans = append(spans, converted)
		if len(spans) > maxSpans {
			readErr = fmt.Errorf("OpenSearch read exceeds %d spans; narrow the time window or index", maxSpans)
			cancel()
		}
	})
	if readErr != nil {
		return nil, readErr
	}
	// A read that ctx ends stops without an error, as a follow does, but the
	// spans it got to are not all of them.
	if ctx.Err() != nil {
		return nil, fmt.Errorf("read spans: %w", context.Cause(ctx))
	}
	return spans, err
}
