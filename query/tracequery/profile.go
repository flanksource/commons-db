package tracequery

import (
	"cmp"
	"errors"
	"fmt"
	"slices"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/logs/opensearch"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/otel/span/layout"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/esdsl"
	"github.com/flanksource/commons-db/query/providers"
)

const (
	traceColumn     = "trace_id"
	serviceColumn   = "service"
	operationColumn = "operation"
)

// profileSource searches the span index of an opentelemetry profile. Which
// traces exist is asked as the values of its trace ID, through the lookup every
// filter dropdown uses, so the profile's search and host-set params bound a
// trace search as they bound its rows.
type profileSource struct {
	ctx        dbcontext.Context
	profile    query.Profile
	definition layout.Definition
	index      providers.SpanIndex
	// read are the document-field options the spans of a trace are read with.
	read                      providers.OpenTelemetryRead
	traceIDField, spanIDField string
}

// holdsSpans reports whether the opentelemetry provider reads a connection type.
func holdsSpans(connectionType string) bool {
	switch connectionType {
	case models.ConnectionTypeOpenTelemetry, models.ConnectionTypeOpenSearch, models.ConnectionTypeElasticSearch:
		return true
	}
	return false
}

// ConnectionProfile is the profile of every span in the index of c, which
// reference names and r may point at another index or format.
func ConnectionProfile(c *models.Connection, r Request) (query.Profile, error) {
	if c == nil {
		return query.Profile{}, fmt.Errorf("source connection %q is required", r.Source)
	}
	if !holdsSpans(c.Type) {
		return query.Profile{}, fmt.Errorf("source %q has unsupported type %q", r.Source, c.Type)
	}
	options := map[string]any{}
	if r.Index != "" {
		options["index"] = r.Index
	}
	if r.Format != "" {
		options["format"] = string(r.Format)
	}
	return query.Profile{Name: r.Source, Provider: query.ProviderConfig{Type: "opentelemetry", Connection: r.Source, Options: options}}, nil
}

// Searchable reports whether traces can be searched through p: its filters are
// in its search or params, where a value lookup applies them.
func Searchable(p query.Profile) bool {
	return p.Provider.Type == "opentelemetry" && p.Query == "" && p.Provider.Options["search"] == nil
}

func newProfileSource(ctx dbcontext.Context, p query.Profile) (profileSource, error) {
	fail := func(err error) (profileSource, error) {
		return profileSource{}, fmt.Errorf("traces of %q: %w", p.Name, err)
	}
	if p.Provider.Type != "opentelemetry" {
		return fail(fmt.Errorf("provider %q holds no spans; expected opentelemetry", p.Provider.Type))
	}
	// Either would be left out of the search, along with what it filters.
	if p.Query != "" || p.Provider.Options["search"] != nil {
		return fail(errors.New("a trace search needs the profile's filters in its search or params, not in query or provider.options.search"))
	}
	if p.Namespace != "" {
		ctx = ctx.WithNamespace(p.Namespace)
	}
	if p.Provider.Connection == "" {
		var err error
		if p.Provider.Connection, err = ctx.DefaultConnection(p.Provider.Type); err != nil {
			return fail(err)
		}
	}
	options := map[string]any{}
	for _, name := range []string{"index", "format"} {
		if value := p.Provider.Options[name]; value != nil {
			options[name] = value
		}
	}
	index, err := providers.ResolveSpanLayout(ctx, providers.SpanLayoutRequest{Connection: p.Provider.Connection, Options: options, Spans: p.Spans})
	if err != nil {
		return fail(err)
	}
	source := profileSource{ctx: ctx, definition: index.Layout, index: index}
	if source.traceIDField, err = index.Layout.SourceField(traceColumn); err != nil {
		return fail(err)
	}
	if source.spanIDField, err = index.Layout.SourceField("span_id"); err != nil {
		return fail(err)
	}
	filterParams := slices.DeleteFunc(slices.Clone(p.Params), func(param query.ParamDef) bool {
		return cmp.Or(param.Role, query.ParamRoleFilter) != query.ParamRoleFilter
	})
	source.profile = query.Profile{
		Name:     p.Name,
		Provider: query.ProviderConfig{Type: p.Provider.Type, Connection: p.Provider.Connection, Options: options},
		Search:   cmp.Or(p.Search, &esdsl.Search{}), Spans: p.Spans, Params: filterParams,
		Columns: []query.ColumnDef{
			{Name: traceColumn, Filter: &query.ColumnFilterDef{Kind: query.ColumnFilterKindTerms}},
		},
	}
	source.read = source.traceRead(options)
	return source, nil
}

// traceRead names the fields the layout resolved, so a row reports the service
// a filter matched on, and declares a numeric timestamp's epoch unit.
func (s profileSource) traceRead(options map[string]any) providers.OpenTelemetryRead {
	clock := s.definition.Fields["timestamp"]
	read := map[string]any{"dateField": clock.Source, "traceIdField": s.traceIDField, "spanIdField": s.spanIDField}
	for name, value := range options {
		read[name] = value
	}
	if service, ok := s.definition.Fields[serviceColumn]; ok {
		read["serviceField"] = service.Source
	}
	read["search"] = &esdsl.Search{TimeFieldFormat: clock.TimeFieldFormat()}
	return providers.OpenTelemetryRead{Connection: s.profile.Provider.Connection, Options: read, Tiebreaker: s.spanIDField, Batch: opensearch.MaxResultWindow}
}

// spanLookup asks which values a column of the profile's spans has.
type spanLookup struct {
	column      string
	from, until string
	// search keeps the values containing it.
	search string
	limit  int
	query.FilterValueScope
	// wholeTraces drops the profile's own filters, for the spans of traces that
	// were already found through them.
	wholeTraces bool
}

func (s profileSource) boundedProfile(lookup spanLookup) (query.Profile, map[string]any) {
	profile, input := s.profile, map[string]any{}
	if lookup.wholeTraces {
		profile.Params, profile.Search = nil, &esdsl.Search{}
	}
	if lookup.column != traceColumn {
		profile.Columns = []query.ColumnDef{{Name: lookup.column, Filter: &query.ColumnFilterDef{Kind: query.ColumnFilterKindTerms}}}
	}
	profile.Params = slices.Clone(profile.Params)
	for _, bound := range []struct {
		name, value string
		role        query.ParamRole
	}{{"trace_window_from", lookup.from, query.ParamRoleTimeFrom}, {"trace_window_until", lookup.until, query.ParamRoleTimeTo}} {
		if bound.value != "" {
			profile.Params = append(profile.Params, query.ParamDef{Name: bound.name, Type: query.ParamTypeDateTime, Role: bound.role})
			input[bound.name] = bound.value
		}
	}
	return profile, input
}
func (s profileSource) values(lookup spanLookup) ([]query.FilterOption, int, error) {
	profile, input := s.boundedProfile(lookup)
	found, total, err := query.LookupFilterValues(s.ctx, query.FilterValueLookupRequest{
		Profile: profile, Input: input, Key: query.ColumnFilterPrefix + lookup.column,
		Search: lookup.search, Limit: lookup.limit, FilterValueScope: lookup.FilterValueScope,
	})
	if err != nil {
		return nil, 0, err
	}
	// The backend's total is an estimate; below the limit every value was named.
	count := len(found)
	if (lookup.CountOnly || count >= lookup.limit) && total != nil {
		count = max(count, int(total.Value))
	}
	return found, count, nil
}

// enforces reports whether the profile holds its spans to a filter a caller
// cannot lift.
func (s profileSource) enforces() bool {
	return s.profile.Search.Query != nil || slices.ContainsFunc(s.profile.Params, func(param query.ParamDef) bool { return param.Hidden })
}

// holds reports whether the profile's filters admit a span of trace id.
func (s profileSource) holds(id string) (bool, error) {
	if !s.enforces() {
		return true, nil
	}
	byID := termsCondition(s.traceIDField, []string{id})
	found, _, err := s.values(spanLookup{column: traceColumn, limit: 1, FilterValueScope: query.FilterValueScope{Latest: true, Where: &byID}})
	return len(found) > 0, err
}
