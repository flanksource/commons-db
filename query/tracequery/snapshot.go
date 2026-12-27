package tracequery

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/flanksource/commons-db/logs/opensearch"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/providers"
)

type clause = map[string]any

// snapshot is one search as first asked: its filters, and the window it was
// asked for. The window's fixed end and the traces already listed keep its
// pages apart, so it holds no scroll or point-in-time in the cluster, which
// would cost a search context on every shard of the index for each search.
type snapshot struct {
	source  profileSource
	search  providers.SpanSearch
	filters []any
	window  any
	clock   string
}

func (s profileSource) snapshot(r Request) (*snapshot, error) {
	compile := func(from, until string, whole bool) (providers.SpanSearch, error) {
		p, input := s.boundedProfile(spanLookup{from: from, until: until, wholeTraces: whole})
		req, err := query.ResolveProfileRequest(s.ctx, p, input)
		if err != nil {
			return providers.SpanSearch{}, err
		}
		return providers.ResolveSpanSearch(s.ctx, req)
	}
	discovery, err := compile(r.From, r.Until, false)
	if err != nil {
		return nil, err
	}
	from, until, err := r.around(traceSlack)
	if err != nil {
		return nil, err
	}
	whole, err := compile(from, until, true)
	if err != nil {
		return nil, err
	}
	clock, err := s.definition.SourceField("timestamp")
	if err != nil {
		return nil, err
	}
	scan := &snapshot{source: s, search: whole, window: whole.Query, clock: clock}
	filters := r.filters()
	if len(filters) == 0 {
		filters = []SpanFilter{{}}
	}
	for _, filter := range filters {
		where, err := filter.condition(s.definition)
		if err != nil {
			return nil, err
		}
		condition, err := discovery.Condition(s.ofTrace(r, where))
		if err != nil {
			return nil, err
		}
		scan.filters = append(scan.filters, condition)
	}
	return scan, nil
}

func (s *snapshot) hits(body clause, after []any) (opensearch.Response, error) {
	if len(after) > 0 {
		body["search_after"] = after
	}
	size := firstBatch
	return withinWindow(&size, func() (opensearch.Response, error) {
		body["size"] = size
		b, err := json.Marshal(body)
		if err != nil {
			return opensearch.Response{}, err
		}
		raw, err := s.search.Searcher.SearchRaw(s.source.ctx, opensearch.Request{Index: s.search.Index, Query: string(b), Limit: strconv.Itoa(size)})
		if err != nil {
			return raw, err
		}
		return raw, raw.Complete()
	})
}

type position struct {
	after   []any
	pending []string
	seen    map[string]bool
	added   []string
	done    bool
	emitted int
}

func (s *snapshot) discover(p *position) error {
	field := s.source.traceIDField
	body := clause{"query": s.filters[0], "_source": false, "sort": []any{clause{s.clock: "desc"}, clause{field: "asc"}, clause{s.source.spanIDField: "asc"}}}
	raw, err := s.hits(body, p.after)
	if err != nil {
		return err
	}
	for _, hit := range raw.Hits.Hits {
		if len(hit.Sort) != 3 || slices.Equal(hit.Sort, p.after) {
			return fmt.Errorf("missing or repeated trace discovery sort keys for %s", hit.ID)
		}
		id, ok := hit.Sort[1].(string)
		if !ok || id == "" {
			return fmt.Errorf("missing trace ID for %s", hit.ID)
		}
		if !p.seen[id] {
			p.seen[id] = true
			p.added = append(p.added, id)
			p.pending = append(p.pending, id)
		}
		p.after = hit.Sort
	}
	p.done = len(raw.Hits.Hits) < body["size"].(int)
	return nil
}

func (s *snapshot) documents(ids []string) clause {
	required := []any{s.window, clause{"terms": clause{s.source.traceIDField: ids}}}
	optional := []any{}
	for i, filter := range s.filters {
		optional = append(optional, clause{"bool": clause{"filter": []any{filter}, "_name": strconv.Itoa(i)}})
	}
	return clause{"query": clause{"bool": clause{"filter": required, "should": optional, "minimum_should_match": 0}},
		"sort": []any{clause{s.source.traceIDField: "asc"}, clause{s.source.spanIDField: "asc"}}}
}

type accumulator struct {
	summary  TraceSummary
	matches  []bool
	newest   time.Time
	previous Span
}

func (s *snapshot) fold(raw opensearch.Response, a *accumulator, emit func(TraceSummary, time.Time) error) error {
	rows, err := s.search.Rows(raw)
	if err != nil {
		return err
	}
	for i, row := range rows {
		span, err := FromRow(row)
		if err != nil {
			return err
		}
		if a.summary.TraceID != span.TraceID {
			if err := a.flush(emit); err != nil {
				return err
			}
			*a = accumulator{matches: make([]bool, len(s.filters))}
		}
		for _, name := range raw.Hits.Hits[i].MatchedQueries {
			n, err := strconv.Atoi(name)
			if err != nil || n < 0 || n >= len(a.matches) {
				return fmt.Errorf("unexpected span predicate %q", name)
			}
			a.matches[n] = true
			if n == 0 && span.StartedAt.After(a.newest) {
				a.newest = span.StartedAt
			}
		}
		if a.previous.SpanID == span.SpanID {
			if _, err := groups([]Span{a.previous, span}); err != nil {
				return err
			}
			continue
		}
		a.previous = span
		a.summary = mergeSummaries(a.summary, summaryOf(span))
	}
	return nil
}
func (a *accumulator) flush(emit func(TraceSummary, time.Time) error) error {
	if a.summary.empty() || slices.Contains(a.matches, false) {
		return nil
	}
	return emit(a.summary.withRootAttributes(), a.newest)
}

func (s *snapshot) hydrate(ids []string) (map[string]Summary, error) {
	results := map[string]Summary{}
	err := s.each(ids, func(t TraceSummary, _ time.Time) error { results[t.TraceID] = t.Summary(); return nil })
	return results, err
}

// each emits the traces among ids that meet all the filters.
func (s *snapshot) each(ids []string, emit func(TraceSummary, time.Time) error) error {
	if len(ids) == 0 {
		return nil
	}
	body := s.documents(ids)
	var a accumulator
	var after []any
	for {
		raw, err := s.hits(body, after)
		if err != nil {
			return err
		}
		if err := s.fold(raw, &a, emit); err != nil {
			return err
		}
		hits := raw.Hits.Hits
		if len(hits) < body["size"].(int) {
			break
		}
		last := hits[len(hits)-1].Sort
		if len(last) != 2 || slices.Equal(last, after) {
			return errors.New("missing or repeated span sort keys")
		}
		after = last
	}
	return a.flush(emit)
}

func (s *snapshot) eligible(ids []string, minimum int) ([]string, error) {
	if minimum <= 1 || len(ids) == 0 {
		return ids, nil
	}
	field := s.source.traceIDField
	body := clause{"query": clause{"bool": clause{"filter": []any{s.window, clause{"terms": clause{field: ids}}}}},
		"aggregations": clause{"__clicky_values": clause{"terms": clause{"field": field, "size": len(ids)}}, "__clicky_total": clause{"cardinality": clause{"field": field}}}}
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	raw, err := s.search.Searcher.SearchRaw(s.source.ctx, opensearch.Request{Index: s.search.Index, Query: string(data), Limit: "0"})
	if err != nil {
		return nil, err
	}
	if err := raw.Complete(); err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(raw.Aggregations["__clicky_values"])
	if err != nil {
		return nil, err
	}
	var result struct {
		Buckets []struct {
			Key   string
			Count int `json:"doc_count"`
		}
	}
	if err := json.Unmarshal(encoded, &result); err != nil {
		return nil, err
	}
	if result.Buckets == nil {
		return nil, errors.New("missing trace span counts")
	}
	counts := map[string]int{}
	for _, b := range result.Buckets {
		counts[b.Key] = b.Count
	}
	return slices.DeleteFunc(ids, func(id string) bool { return counts[id] < minimum }), nil
}

func (s *snapshot) batch(r Request, p *position) (SearchResult, error) {
	result := SearchResult{Traces: []Summary{}, AsOf: r.AsOf}
	for len(result.Traces) < r.limit() {
		if len(p.pending) == 0 {
			if p.done {
				break
			}
			if err := s.discover(p); err != nil {
				return result, err
			}
			if len(p.pending) > 0 {
				var err error
				p.pending, err = s.eligible(p.pending, r.MinSpans)
				if err != nil {
					return result, err
				}
			}
			if len(p.pending) == 0 {
				continue
			}
		}
		count := min(len(p.pending), r.limit()-len(result.Traces))
		ids := p.pending[:count]
		rows, err := s.hydrate(ids)
		if err != nil {
			return result, err
		}
		for _, id := range ids {
			if row, ok := rows[id]; ok && row.SpanCount >= r.MinSpans {
				result.Traces = append(result.Traces, row)
			}
		}
		p.pending = p.pending[count:]
	}
	p.emitted += len(result.Traces)
	result.Total = p.emitted
	result.TotalIsMinimum = !p.done || len(p.pending) > 0
	if p.done && len(s.filters) == 1 {
		result.Total += len(p.pending)
		result.TotalIsMinimum = false
	}
	return result, nil
}
