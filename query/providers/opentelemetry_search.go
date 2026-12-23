package providers

import (
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/esdsl"
)

// buildOpenTelemetryRequest compiles the profile's search specification and
// composes the runtime column filters onto it.
func buildOpenTelemetryRequest(
	req query.ProviderRequest,
	options OpenTelemetryOptions,
	page openSearchPage,
	mappings openSearchMappings,
) (openSearchRequest, error) {
	if req.Search != nil {
		return canonicalSearchRequest(req, page, options.Layout)
	}
	search, err := openTelemetrySearch(options)
	if err != nil {
		return openSearchRequest{}, err
	}
	withTraceTimeFormat(&search, options, mappings.time)
	// A declared order is the profile's, and it is what a cursor is cut from,
	// so it wins over the trace-shaped default sort.
	if len(req.Order) > 0 {
		search.Sort = nil
	}
	compiled, err := esdsl.Compile(esdsl.CompileRequest{
		Search:           search,
		Params:           openSearchParamBindings(req),
		Referenced:       openSearchReferencedParams(req),
		PageSize:         page.size,
		TimeFieldMapping: mappings.time,
	})
	if err != nil {
		return openSearchRequest{}, err
	}
	if !options.SourceFields {
		if err := assertDeclaredSpanFormat(req, options); err != nil {
			return openSearchRequest{}, err
		}
		if err := translateCompiledFields(&compiled, options.rowPathTarget); err != nil {
			return openSearchRequest{}, err
		}
	}
	if len(req.Order) > 0 {
		compiled.Body["sort"] = openSearchSort(req.Order)
	}
	resolveExactFields(compiled.Body, mappings.fields)
	if err := applyOpenSearchFilters(compiled.Body, req.Filters, compiled.ParamUses, &openSearchFilterMappings{fields: mappings.fields}); err != nil {
		return openSearchRequest{}, err
	}
	applyOpenSearchPage(compiled.Body, page)
	return openSearchRequest{body: compiled.Body, limit: compiled.Size, capped: compiled.Capped}, nil
}

// openTelemetrySearch layers the trace-shaped options underneath the
// specification: they fill what the author left unset and never override it, so
// a profile can opt out of any default by stating its own.
func openTelemetrySearch(options OpenTelemetryOptions) (esdsl.Search, error) {
	limit, err := openSearchLimit(string(options.Limit))
	if err != nil {
		return esdsl.Search{}, err
	}
	var search esdsl.Search
	if options.Search != nil {
		search = *options.Search
	}
	if len(search.Sort) == 0 {
		search.Sort = []esdsl.SortBy{{Field: options.DateField, Order: "desc"}}
	}
	if search.TimeField == "" {
		search.TimeField = options.DateField
	}
	if len(options.SelectFields) > 0 && len(search.Fields) == 0 {
		search.StoredFields = []string{"*"}
		search.Fields = options.SelectFields
	}
	if len(options.SourceExcludes) > 0 && search.Source == nil {
		search.Source = &esdsl.Source{Excludes: options.SourceExcludes}
	}
	if limit > 0 && search.Size == nil {
		search.Size = &limit
	}
	return search, nil
}

// withTraceTimeFormat fills Jaeger's epoch-millisecond startTimeMillis format
// once the field's mapping is known. A numeric mapping needs it to encode a
// bound; Jaeger's own index template maps the field as a date with an
// epoch_millis format, which already says how, and must not carry one.
func withTraceTimeFormat(search *esdsl.Search, options OpenTelemetryOptions, mapping *esdsl.TimeFieldMapping) {
	if search.TimeFieldFormat != "" || options.Format != "jaeger" || search.TimeField != "startTimeMillis" {
		return
	}
	if mapping != nil && (mapping.Type == "date" || mapping.Type == "date_nanos") {
		return
	}
	search.TimeFieldFormat = esdsl.TimeFieldFormatEpochMillis
}
