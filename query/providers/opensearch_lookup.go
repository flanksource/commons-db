package providers

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/logs/opensearch"
	"github.com/flanksource/commons-db/otel/span/layout"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/esdsl"
)

func (opensearchProvider) LookupFilterValues(ctx context.Context, req query.ProviderRequest, lookup query.FilterValueSearch) ([]query.FilterOption, *query.Total, error) {
	runtime, err := openSearchClient(ctx, req)
	if err != nil {
		return nil, nil, err
	}
	mapping := runtime.mappingRequest(req)
	mapping.Lookup = lookup.Binding.Field
	mappings, err := resolveOpenSearchMappings(ctx, mapping)
	if err != nil {
		return nil, nil, err
	}
	// A value lookup reads an aggregation rather than hits, so it wants the
	// query body without a page position on it.
	request, err := buildOpenSearchRequest(req, runtime.options, openSearchPage{}, mappings)
	if err != nil {
		return nil, nil, err
	}
	if req.Search != nil {
		return lookupCanonicalFilterValues(ctx, runtime.searcher, openSearchValuesSource{Index: runtime.options.Index, Body: request.body}, lookup, runtime.options.Layout)
	}
	field, listable := mappings.fields.Exact(lookup.Binding.Field)
	if !listable {
		// A text field with no keyword beside it has no values to list; its
		// filter still takes a typed one.
		return nil, nil, nil
	}
	lookup.Binding.Field = field
	return lookupOpenSearchFilterValues(ctx, runtime.searcher, openSearchValuesSource{
		Index: runtime.options.Index, Body: request.body,
	}, lookup)
}

func (openTelemetryProvider) LookupFilterValues(ctx context.Context, req query.ProviderRequest, lookup query.FilterValueSearch) ([]query.FilterOption, *query.Total, error) {
	runtime, err := openTelemetrySearchClient(ctx, req)
	if err != nil {
		return nil, nil, err
	}
	mapping, err := runtime.mappingRequest(req)
	if err != nil {
		return nil, nil, err
	}
	mapping.Lookup = lookup.Binding.Field
	mappings, err := resolveOpenSearchMappings(ctx, mapping)
	if err != nil {
		return nil, nil, err
	}
	request, err := buildOpenTelemetryRequest(req, runtime.options, openSearchPage{}, mappings)
	if err != nil {
		return nil, nil, err
	}
	source := openSearchValuesSource{Index: runtime.options.Index, Body: request.body}
	if err := source.scope(lookup, runtime.options); err != nil {
		return nil, nil, err
	}
	if req.Search != nil {
		return lookupCanonicalFilterValues(ctx, runtime.searcher, source, lookup, runtime.options.Layout)
	}
	// The binding being listed was resolved from the profile like any filter, so
	// it is held to the same span format as the filters beside it.
	looked := query.ProviderRequest{Options: req.Options, Filters: []query.ColumnFilterValue{{Field: lookup.Binding.Field, Nested: lookup.Binding.Nested}}}
	if err := assertDeclaredSpanFormat(looked, runtime.options); err != nil {
		return nil, nil, err
	}
	field, listable := mappings.fields.Exact(lookup.Binding.Field)
	if !listable {
		// A text field with no keyword beside it has no values to list; its
		// filter still takes a typed one.
		return nil, nil, nil
	}
	lookup.Binding.Field = field
	return lookupOpenSearchFilterValues(ctx, runtime.searcher, source, lookup)
}

// openSearchValuesSource is the index and query body a value lookup aggregates
// over, and the date field its values are ordered by, if any.
type openSearchValuesSource struct {
	Index  string
	Body   map[string]any
	Latest string
	// clock is the unit Latest is stored in.
	clock layout.Field
}

// scope applies the document-field condition and newest-first order of a span
// lookup, which its layout or options resolved.
func (s *openSearchValuesSource) scope(lookup query.FilterValueSearch, options OpenTelemetryOptions) error {
	if lookup.Latest || lookup.Newest != nil {
		s.Latest = options.DateField
		if options.Layout != nil {
			s.clock = options.Layout.Fields["timestamp"]
			var err error
			if s.Latest, err = options.Layout.SourceField("timestamp"); err != nil {
				return err
			}
		}
	}
	if lookup.Where == nil {
		return nil
	}
	compiled, err := esdsl.Compile(esdsl.CompileRequest{Search: esdsl.Search{Query: lookup.Where}})
	if err != nil {
		return fmt.Errorf("scope value lookup: %w", err)
	}
	filters := []any{compiled.Body["query"]}
	if existing, ok := s.Body["query"]; ok {
		filters = append([]any{existing}, filters...)
	}
	s.Body["query"] = map[string]any{"bool": map[string]any{"filter": filters}}
	return nil
}

// lookupCanonicalFilterValues lists the values of a canonical field. An index
// may hold an attribute both in a field and in a nested list; it lists both,
// the list only for documents without the field, which is read first.
func lookupCanonicalFilterValues(ctx context.Context, searcher *opensearch.Searcher, source openSearchValuesSource, lookup query.FilterValueSearch, resolved *layout.Definition) ([]query.FilterOption, *query.Total, error) {
	options, total, err := lookupCanonicalField(ctx, searcher, source, lookup, resolved)
	if _, mapped := resolved.Fields[lookup.Binding.Field]; err != nil || !mapped {
		return options, total, err
	}
	targets, err := resolved.SourceTargets(lookup.Binding.Field)
	if err != nil {
		return nil, nil, err
	}
	for _, target := range targets {
		if target.Nested == "" {
			source = source.without(target.Field)
			continue
		}
		listed := lookup
		listed.Binding.Field, listed.Binding.Nested, listed.Binding.Where = target.Field, target.Nested, target.Where
		more, listedTotal, err := lookupOpenSearchFilterValues(ctx, searcher, source, listed)
		if err != nil {
			return nil, nil, err
		}
		options = mergeFilterOptions(options, more)
		// How many values the two share is unknown past the limit, so this is the
		// fewest there can be.
		total = &query.Total{Value: max(total.Value, listedTotal.Value, int64(len(options)))}
		if lookup.Limit > 0 && len(options) > lookup.Limit {
			options = options[:lookup.Limit]
		}
	}
	return options, total, nil
}

// without is s narrowed to the documents that have no field.
func (s openSearchValuesSource) without(field string) openSearchValuesSource {
	narrowed := map[string]any{"must_not": []any{map[string]any{"exists": map[string]any{"field": field}}}}
	if existing, ok := s.Body["query"]; ok {
		narrowed["filter"] = []any{existing}
	}
	body := map[string]any{}
	maps.Copy(body, s.Body)
	body["query"] = map[string]any{"bool": narrowed}
	s.Body = body
	return s
}

// mergeFilterOptions adds the counts of the values in both lists, most frequent
// first.
func mergeFilterOptions(first, second []query.FilterOption) []query.FilterOption {
	merged := slices.Clone(first)
	for _, option := range second {
		if at := slices.IndexFunc(merged, func(known query.FilterOption) bool { return known.Value == option.Value }); at >= 0 {
			merged[at].Count += option.Count
		} else {
			merged = append(merged, option)
		}
	}
	slices.SortStableFunc(merged, func(a, b query.FilterOption) int { return cmp.Compare(b.Count, a.Count) })
	return merged
}

func lookupCanonicalField(ctx context.Context, searcher *opensearch.Searcher, source openSearchValuesSource, lookup query.FilterValueSearch, resolved *layout.Definition) ([]query.FilterOption, *query.Total, error) {
	canonical := lookup.Binding.Field
	if lookup.Binding.Nested != "" {
		return nil, nil, fmt.Errorf("canonical value lookups resolve nested attributes from the span layout, not the column binding")
	}
	// "attributes" and "resource" stand for the names of the attributes a
	// nested list holds.
	for _, list := range resolved.Nested {
		if canonical+"." == list.Prefix {
			lookup.Binding.Field, lookup.Binding.Nested = list.Key, list.Path
			return lookupOpenSearchFilterValues(ctx, searcher, source, lookup)
		}
	}
	target, err := resolved.SourceTarget(canonical)
	if err != nil {
		return nil, nil, err
	}
	if target.Nested != "" {
		// Nested attribute values are the keyword strings the tags carry: there is
		// no unit or enum to map back, so the options are returned as read.
		lookup.Binding.Field, lookup.Binding.Nested, lookup.Binding.Where = target.Field, target.Nested, target.Where
		return lookupOpenSearchFilterValues(ctx, searcher, source, lookup)
	}
	field := target.Field
	if canonical == "status" {
		options := []query.FilterOption{}
		for _, value := range []string{"unset", "ok", "error"} {
			if len(resolved.Fields[canonical].Values) > 0 {
				if _, ok := resolved.Fields[canonical].Values[value]; !ok {
					continue
				}
			}
			if lookup.Search == "" || strings.Contains(value, strings.ToLower(lookup.Search)) {
				options = append(options, query.FilterOption{Value: value})
			}
		}
		return options, &query.Total{Value: int64(len(options)), Exact: true}, nil
	}
	lookup.Binding.Field = field
	options, total, err := lookupOpenSearchFilterValues(ctx, searcher, source, lookup)
	if err != nil {
		return nil, nil, err
	}
	for index, option := range options {
		value, err := resolved.CanonicalValue(canonical, option.Value)
		if err != nil {
			return nil, nil, err
		}
		options[index].Value = fmt.Sprint(value)
	}
	return options, total, nil
}

// lookupOpenSearchFilterValues adapts the searcher's distinct-value lookup to
// the filter options a bound column offers.
func lookupOpenSearchFilterValues(ctx context.Context, searcher *opensearch.Searcher, source openSearchValuesSource, lookup query.FilterValueSearch) ([]query.FilterOption, *query.Total, error) {
	binding := lookup.Binding
	if lookup.Newest != nil {
		return newestOpenSearchFilterValues(ctx, searcher, source, lookup)
	}
	result, err := searcher.DistinctValues(ctx, opensearch.ValuesRequest{
		Index:  source.Index,
		Field:  binding.Field,
		Search: lookup.Search,
		Limit:  lookup.Limit,
		Body:   source.Body,
		Latest: source.Latest, Few: lookup.Few, CountOnly: lookup.CountOnly,
		// A nested field's values live in entries the parent document does not
		// carry, so the lookup has to descend the same way the filter does — and
		// pin the same entry, or it would offer the values of every other tag as
		// choices for this one.
		Nested: binding.Nested,
		Where:  binding.Where,
	})
	if err != nil {
		return nil, nil, err
	}
	if lookup.Latest && result.Incomplete != "" {
		return nil, nil, fmt.Errorf("the newest values of %s would be missing some: %s", binding.Field, result.Incomplete)
	}
	options := make([]query.FilterOption, 0, len(result.Values))
	for _, value := range result.Values {
		options = append(options, query.FilterOption{Value: value.Value, Count: value.Count})
	}
	// The total comes from a cardinality aggregation, which OpenSearch computes
	// approximately past its precision threshold. Reporting it as inexact is
	// what stops an estimate being rendered as a count.
	return options, &query.Total{Value: int64(result.Total)}, nil
}

func newestOpenSearchFilterValues(ctx context.Context, searcher *opensearch.Searcher, source openSearchValuesSource, lookup query.FilterValueSearch) ([]query.FilterOption, *query.Total, error) {
	if lookup.Binding.Nested != "" || lookup.Search != "" {
		return nil, nil, fmt.Errorf("the newest values of %s cannot be searched or read from a nested field", lookup.Binding.Field)
	}
	result, err := searcher.NewestValues(ctx, opensearch.NewestRequest{
		Index: source.Index, Field: lookup.Binding.Field, Latest: source.Latest, Body: source.Body,
		Offset: *lookup.Newest, Size: lookup.Limit,
	})
	if err != nil {
		return nil, nil, err
	}
	if result.Incomplete != "" {
		return nil, nil, fmt.Errorf("the newest values of %s would be missing some: %s", lookup.Binding.Field, result.Incomplete)
	}
	options := make([]query.FilterOption, len(result.Values))
	for index, value := range result.Values {
		newest, err := epochTime(source.clock, value.Latest)
		if err != nil {
			return nil, nil, fmt.Errorf("the newest %s: %w", lookup.Binding.Field, err)
		}
		options[index] = query.FilterOption{Value: value.Value, Newest: newest}
	}
	return options, nil, nil
}

// epochTime reads the sort key of a time field: a date sorts as milliseconds
// and date_nanos as nanoseconds, whatever its format, and a number as its unit.
func epochTime(clock layout.Field, key any) (time.Time, error) {
	number, err := strconv.ParseInt(fmt.Sprint(key), 10, 64)
	if err != nil {
		return time.Time{}, fmt.Errorf("sort key %v of %s is not a time", key, clock.Source)
	}
	unit := cmp.Or(clock.Unit, "ms")
	if clock.Type == "date_nanos" {
		unit = "ns"
	}
	scale, ok := map[string]time.Duration{"s": time.Second, "ms": time.Millisecond, "us": time.Microsecond, "ns": 1}[unit]
	if !ok {
		return time.Time{}, fmt.Errorf("unknown time unit %q of %s", unit, clock.Source)
	}
	return time.Unix(0, number*int64(scale)).UTC(), nil
}
