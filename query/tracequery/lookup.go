package tracequery

import (
	"cmp"
	stdcontext "context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/flanksource/clicky/entity"
	"github.com/flanksource/commons-db/inspect"
	"github.com/flanksource/commons-db/otel/span/layout"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/esdsl"
)

const (
	// maxOptions is the most values one lookup offers.
	maxOptions = 500
	// scopeTraces is how many of the traces the first filter finds the values
	// of the next are read from.
	scopeTraces = 1000
	// attributePrefix names the filter offering one attribute's values; the
	// attributes filter itself offers the attributes there are.
	attributesFilter, attributePrefix = "attributes", "attribute:"
)

// Lookup asks what one filter of a search offers.
type Lookup struct {
	// Filter is services, operations, attributes, or attribute:<key>.
	Filter string
	// Query keeps the values containing it.
	Query string
	// Group is the span filter Filter belongs to: 0 for the request's own, or
	// one more than its place in Request.And.
	Group int
}

// LookupResult is clicky's lookup response, and when to ask again.
type LookupResult struct {
	entity.LookupResponse
	// RefreshAfterMs is when these values are worth asking for again: soon when
	// newer ones are being found already.
	RefreshAfterMs int64 `json:"refreshAfterMs"`
}

// option is a value a filter offers and how many spans have it.
type option struct {
	value, label string
	count        int64
}

// Lookup is the values one filter offers over r's window, those that some span
// matching the rest of its group has. A group after the first offers only what
// the newest traces the first finds have.
func (s Service) Lookup(ctx stdcontext.Context, r Request, lookup Lookup) (LookupResult, error) {
	if err := r.validate(); err != nil {
		return LookupResult{}, err
	}
	key, known := strings.CutPrefix(lookup.Filter, attributePrefix)
	if known = known && key != "" || slices.Contains([]string{"services", "operations", attributesFilter}, lookup.Filter); !known {
		return LookupResult{}, fmt.Errorf("unknown trace filter %q: expected services, operations, attributes or attribute:<key>", lookup.Filter)
	}
	if lookup.Group < 0 || lookup.Group > len(r.And) {
		return LookupResult{}, fmt.Errorf("filter group %d does not exist: the search has %d", lookup.Group, len(r.And)+1)
	}
	siblings := r.own()
	if lookup.Group > 0 {
		siblings = r.And[lookup.Group-1]
	}
	siblings = siblings.without(lookup.Filter)
	asked := cacheIdentity(r, siblings, lookup)
	r, err := r.window(time.Now())
	if err != nil {
		return LookupResult{}, err
	}
	if s.Read != nil {
		options, err := s.hostOptions(ctx, r, siblings, lookup)
		return lookupResult(lookup, options, time.Minute), err
	}

	var mu sync.Mutex
	refresh := 30 * time.Minute
	report := inspect.ObserverFrom(ctx)
	ctx = inspect.WithObserver(ctx, func(observation inspect.Observation) {
		if observation.Policy == string(inspect.CacheClassTraceValues) {
			mu.Lock()
			refresh = min(refresh, refreshAfter(observation.Cache, time.Now()))
			mu.Unlock()
		}
		if report != nil {
			report(observation)
		}
	})
	source, err := s.source(ctx, r)
	if err != nil {
		return LookupResult{}, err
	}
	options, err := source.options(r, siblings, lookup, asked)
	if err != nil {
		return LookupResult{}, err
	}
	return lookupResult(lookup, options, refresh), nil
}

// refreshAfter is when a cached answer is worth asking for again: once it is no
// longer fresh, or, when it is not now, once the load behind it should be done.
func refreshAfter(cache inspect.CacheMetadata, now time.Time) time.Duration {
	if cache.RetryAfterMS > 0 {
		return time.Duration(cache.RetryAfterMS) * time.Millisecond
	}
	if left := cache.FreshUntil.Sub(now); left > 0 {
		return max(left, time.Second)
	}
	return max(time.Second, time.Duration(cache.LoadMS)*time.Millisecond*5/4)
}

// without is f less the part the filter named sets, which must not narrow what
// it offers.
func (f SpanFilter) without(filter string) SpanFilter {
	switch filter {
	case "services":
		f.Services = nil
	case "operations":
		f.Operations = nil
	case attributesFilter:
	default:
		key := strings.TrimPrefix(filter, attributePrefix)
		f.Attributes = maps.Clone(f.Attributes)
		maps.DeleteFunc(f.Attributes, func(expr string, _ Mode) bool { return attributeKey(expr) == key })
	}
	return f
}

// cacheIdentity is the question a lookup asks, in the request's own terms: a
// lookback is the same question whenever it is asked.
func cacheIdentity(r Request, siblings SpanFilter, lookup Lookup) string {
	first := SpanFilter{}
	if lookup.Group > 0 {
		first = r.own()
	}
	if r.Lookback == "" && r.From == "" {
		r.Lookback = defaultLookback
	}
	encoded, err := json.Marshal([]any{r.Lookback, r.From, r.Until, r.TraceID, siblings, first, lookup.Filter})
	if err != nil {
		panic(fmt.Sprintf("encode trace lookup identity: %v", err))
	}
	return string(encoded)
}

// options reads a filter's values through the lookup every profile filter uses,
// so the profile's own filters bound them too.
func (s profileSource) options(r Request, siblings SpanFilter, lookup Lookup, asked string) ([]option, error) {
	where, err := siblings.condition(s.definition)
	if err != nil {
		return nil, err
	}
	scope := query.FilterValueScope{Where: s.ofTrace(r, where), CacheAs: asked}
	if first := r.own(); lookup.Group > 0 && !first.empty() {
		condition, err := first.condition(s.definition)
		if err != nil {
			return nil, err
		}
		scope.Within = func(ctx stdcontext.Context) (*esdsl.Condition, error) {
			within := s
			within.ctx = s.ctx.Wrap(ctx)
			traces, err := within.newest(r, s.ofTrace(r, condition), 0, scopeTraces)
			if len(traces) == 0 {
				return &esdsl.Condition{Op: esdsl.OpBool, Conditions: []esdsl.Condition{{Op: esdsl.OpMatchAll, Occur: esdsl.OccurMustNot}}}, err
			}
			byID := termsCondition(s.traceIDField, optionValues(traces))
			return &byID, err
		}
	}
	columns, label, value := []string{}, func(value string) string { return value }, func(value string) string { return value }
	// own are the spans with the attribute itself, whose resource's is not theirs.
	var own layout.ValueSource
	switch key := strings.TrimPrefix(lookup.Filter, attributePrefix); lookup.Filter {
	case "services":
		columns = append(columns, serviceColumn)
	case "operations":
		columns = append(columns, operationColumn)
	case attributesFilter:
		return s.attributeKeys(r, scope, lookup.Query)
	case attributePrefix + key:
		value = func(value string) string { return key + "=" + value }
		columns = s.attributeColumns(key)
		if len(columns) == 0 {
			return nil, fmt.Errorf("the index holds no attribute %q", key)
		}
		if own, err = s.definition.AttributeSource("attributes."+key, esdsl.OpExists); err != nil {
			return nil, err
		}
	}
	counts := map[string]int64{}
	for _, column := range columns {
		scope := scope
		if !strings.HasPrefix(column, "attributes.") {
			for _, holds := range own.Holds {
				holds.Occur = esdsl.OccurMustNot
				scope.Where = esdsl.AllOf(scope.Where, &holds)
			}
		}
		found, _, err := s.values(spanLookup{column: column, from: r.From, until: r.Until, search: lookup.Query, limit: maxOptions, FilterValueScope: scope})
		if err != nil {
			return nil, err
		}
		for _, item := range found {
			counts[item.Value] += item.Count
		}
	}
	options := []option{}
	for text, count := range counts {
		options = append(options, option{value: value(text), label: label(text), count: count})
	}
	return options, nil
}

// attributeColumns are where the values of an attribute are read from: the
// scopes that map a field for it or have a nested list that would hold it. The
// resource's service.name is the span's service, where a field is mapped for it.
func (s profileSource) attributeColumns(key string) []string {
	columns := []string{}
	for _, scope := range []string{"attributes.", "resource."} {
		_, mapped := s.definition.Fields[serviceColumn]
		if mapped && key == derivedServiceAttribute && scope == "resource." {
			columns = append(columns, serviceColumn)
			continue
		}
		_, mapped = s.definition.Fields[scope+key]
		if mapped || slices.ContainsFunc(s.definition.Nested, func(list layout.NestedAttributes) bool { return list.Prefix == scope }) {
			columns = append(columns, scope+key)
		}
	}
	return columns
}

// attributeKeys are the attributes the index maps a field for, and those its
// nested lists hold.
func (s profileSource) attributeKeys(r Request, scope query.FilterValueScope, search string) ([]option, error) {
	counts := map[string]int64{}
	for canonical := range s.definition.Fields {
		for _, prefix := range []string{"attributes.", "resource."} {
			if key, ok := strings.CutPrefix(canonical, prefix); ok && strings.Contains(strings.ToLower(key), strings.ToLower(search)) {
				counts[key] += 0
			}
		}
	}
	for _, list := range s.definition.Nested {
		found, _, err := s.values(spanLookup{column: strings.TrimSuffix(list.Prefix, "."), from: r.From, until: r.Until, search: search, limit: maxOptions, FilterValueScope: scope})
		if err != nil {
			return nil, err
		}
		for _, item := range found {
			counts[item.Value] += item.Count
		}
	}
	options := []option{}
	for key, count := range counts {
		options = append(options, option{value: key, label: key, count: count})
	}
	return options, nil
}

// hostOptions reads a filter's values from the host's own spans: those of the
// newest traces that pass the rest of the search.
func (s Service) hostOptions(ctx stdcontext.Context, r Request, siblings SpanFilter, lookup Lookup) ([]option, error) {
	scope := r
	scope.Offset, scope.Limit, scope.MinSpans, scope.And = 0, scopeTraces, 0, nil
	if lookup.Group == 0 {
		scope = scope.with(siblings)
	} else {
		scope.And = []SpanFilter{siblings}
	}
	result, err := s.Search(ctx, scope)
	if err != nil || len(result.Traces) == 0 {
		return nil, err
	}
	ids := []string{}
	for _, trace := range result.Traces {
		ids = append(ids, trace.TraceID)
	}
	spans, err := s.ReadSpans(ctx, r, ReadOptions{IDs: ids})
	if err != nil {
		return nil, err
	}
	counts := map[string]option{}
	for _, span := range spans {
		if !InWindow(span, r) || !siblings.matches(span) {
			continue
		}
		for _, item := range spanOptions(span, lookup.Filter) {
			if strings.Contains(strings.ToLower(item.label), strings.ToLower(lookup.Query)) {
				item.count = counts[item.value].count + 1
				counts[item.value] = item
			}
		}
	}
	return slices.Collect(maps.Values(counts)), nil
}

func spanOptions(span Span, filter string) []option {
	switch filter {
	case "services":
		return []option{{value: span.Service, label: span.Service}}
	case "operations":
		return []option{{value: span.Operation, label: span.Operation}}
	}
	options := []option{}
	if filter == attributesFilter {
		keys := map[string]string{}
		maps.Copy(keys, scalarText(span.Resource))
		maps.Copy(keys, scalarText(span.Attributes))
		for key := range keys {
			options = append(options, option{value: key, label: key})
		}
		return options
	}
	// A span attribute wins over a resource attribute of the same key, even one
	// that cannot be offered.
	key := strings.TrimPrefix(filter, attributePrefix)
	value, own := span.Attributes[key]
	if !own {
		value = span.Resource[key]
	}
	if text, ok := scalarText(map[string]any{key: value})[key]; ok {
		options = append(options, option{value: key + "=" + text, label: text})
	}
	return options
}

func (r Request) with(f SpanFilter) Request {
	r.Services, r.Operations, r.Statuses, r.Attributes, r.MinDuration, r.MaxDuration = f.Services, f.Operations, f.Statuses, f.Attributes, f.MinDuration, f.MaxDuration
	return r
}

// lookupResult offers the most frequent of options, up to maxOptions.
func lookupResult(lookup Lookup, options []option, refresh time.Duration) LookupResult {
	filter := entity.LookupFilter{Multi: true, Options: map[string]entity.LookupNode{}, Counts: map[string]int{}, Truncated: len(options) >= maxOptions, Total: len(options)}
	slices.SortFunc(options, func(a, b option) int {
		return cmp.Or(cmp.Compare(b.count, a.count), cmp.Compare(a.value, b.value))
	})
	for _, item := range options[:min(len(options), maxOptions)] {
		filter.Options[item.value] = entity.LookupNode{Kind: "text", Plain: item.label, Text: item.label}
		if item.count > 0 {
			filter.Counts[item.value] = int(item.count)
		}
	}
	return LookupResult{LookupResponse: entity.LookupResponse{Filters: map[string]entity.LookupFilter{lookup.Filter: filter}}, RefreshAfterMs: refresh.Milliseconds()}
}
