package providers

import (
	"fmt"
	"iter"
	"slices"
	"strings"

	dbconnection "github.com/flanksource/commons-db/connection"
	"github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/logs/opensearch"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/otel/span"
	"github.com/flanksource/commons-db/otel/span/layout"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/esdsl"
	"github.com/flanksource/commons-db/query/providers/internal/providerkit"
	opensearchgo "github.com/opensearch-project/opensearch-go/v2"
)

func init() {
	query.RegisterProvider(&openTelemetryProvider{})
}

type openTelemetryProvider struct{}

var _ query.ColumnInspectionProvider = openTelemetryProvider{}

func (openTelemetryProvider) Type() string { return "opentelemetry" }

func (openTelemetryProvider) BackendCapabilities(
	_ context.Context,
	req query.ProviderRequest,
) (dbconnection.BackendCapabilities, error) {
	options, err := query.DecodeOptions[OpenTelemetryOptions](req.Options)
	if err != nil {
		return dbconnection.BackendCapabilities{}, err
	}
	options.withDefaults()
	return documentArrayCapabilities("opentelemetry", options.Index), nil
}

type OpenTelemetryOptions struct {
	Layout  *layout.Definition `json:"-"`
	RawRows bool               `json:"-"`
	// SourceFields marks a search written in document fields, as a span read
	// resolves them from the span layout, rather than in the row paths a
	// profile's columns and conditions name. Its fields are not translated.
	SourceFields bool `json:"-"`
	OpenSearchPagingOptions
	Format    string `json:"format,omitempty"`
	Index     string `json:"index,omitempty"`
	DateField string `json:"dateField,omitempty"`
	// The field options name the document fields a span is normalized from,
	// ahead of the names normalization tries on its own. A profile's canonical
	// `spans` mappings are a helper layered on top, not a replacement.
	TraceIDField   string   `json:"traceIdField,omitempty"`
	SpanIDField    string   `json:"spanIdField,omitempty"`
	ParentIDField  string   `json:"parentIdField,omitempty"`
	ParentRefType  string   `json:"parentRefType,omitempty"`
	ServiceField   string   `json:"serviceField,omitempty"`
	OperationField string   `json:"operationField,omitempty"`
	StatusFields   []string `json:"statusFields,omitempty"`
	// Unwrap rewrites document fields before normalization: key/value lists
	// into objects, JSON-encoded text into the value it holds.
	Unwrap         []span.UnwrapRule `json:"unwrap,omitempty"`
	SelectFields   []string          `json:"selectFields,omitempty"`
	SourceExcludes []string          `json:"sourceExcludes,omitempty"`
	Limit          OpenSearchLimit   `json:"limit,omitempty"`

	// Search is the structured search specification. The trace-shaped options
	// above fill whatever it leaves unset.
	Search *esdsl.Search `json:"search,omitempty"`
}

type openTelemetryRuntime struct {
	threshold int
	searcher  *opensearch.Searcher
	sampler   *opensearchgo.Client
	options   OpenTelemetryOptions
	paging    openSearchPagingMode
	// spanLayout is the connection's span_layout property, unparsed.
	spanLayout string
}

// PagingModes matches the nested OpenSearch connection: from/size inside the
// index result window and its configured backend cursor past it.
func (openTelemetryProvider) PagingModes() query.PagingMode {
	return query.PagingOffset | query.PagingCursor
}

// SupportsRequestSort reports yes, for the same reason OpenSearch does: it is
// the same search body underneath.
func (openTelemetryProvider) SupportsRequestSort() bool { return true }

// NaturalOrder gives an unordered profile the order its executed search sorts
// by — the search's own sort, else the date field newest first — so it can be
// paged like OpenSearch. A sort with no field (no date field configured) names
// no order.
func (openTelemetryProvider) NaturalOrder(config query.ProviderConfig) (query.Order, error) {
	opts, err := query.DecodeOptions[OpenTelemetryOptions](config.Options)
	if err != nil {
		return nil, err
	}
	search, err := openTelemetrySearch(opts)
	if err != nil {
		return nil, err
	}
	search.Sort = slices.DeleteFunc(search.Sort, func(by esdsl.SortBy) bool {
		return strings.TrimSpace(by.Field) == ""
	})
	return searchNaturalOrder(&search), nil
}

func (p openTelemetryProvider) Execute(ctx context.Context, req query.ProviderRequest) ([]query.Row, error) {
	return drainOpenSearch(ctx, p, req)
}

func (openTelemetryProvider) InspectColumnFilters(
	ctx context.Context,
	req query.ProviderRequest,
	columns []query.ColumnDef,
) (query.ColumnInspectionResult, error) {
	runtime, err := openTelemetrySearchClient(ctx, req)
	if err != nil {
		return query.ColumnInspectionResult{}, err
	}
	mapping, err := runtime.mappingRequest(req)
	if err != nil {
		return query.ColumnInspectionResult{}, err
	}
	inspected, translated, disabled := openTelemetryInspectionColumns(columns, runtime.options)
	result, err := inspectOpenSearchColumnFilters(
		ctx,
		req,
		inspected,
		mapping,
	)
	if err != nil {
		return query.ColumnInspectionResult{}, err
	}
	return translatedInspectionResult(result, translated, disabled), nil
}

// openTelemetryInspectionColumns points each column's probe at the backend
// field its row path was read from, by the same translation its filter binding
// uses. A column whose path has no field is not probed: it is suggested off.
// translated holds the target of every column probed through a translation.
func openTelemetryInspectionColumns(columns []query.ColumnDef, options OpenTelemetryOptions) (inspected []query.ColumnDef, translated map[string]query.TranslatedFilterTarget, disabled []string) {
	translated = map[string]query.TranslatedFilterTarget{}
	for _, column := range columns {
		if column.Filter != nil && column.Filter.Field != "" {
			inspected = append(inspected, column)
			continue
		}
		target := options.rowPathTarget(column.InspectedField())
		if target.Unfilterable != "" {
			disabled = append(disabled, column.Name)
			continue
		}
		translated[column.Name] = target
		column.Source = target.Target.Field
		inspected = append(inspected, column)
	}
	return inspected, translated, disabled
}

// translatedInspectionResult keeps the translation the single source of a
// column's backend selection: a suggestion repeats neither the field it
// translates to nor the entry it pins, which a declared field would replace
// with a field and no entry.
func translatedInspectionResult(result query.ColumnInspectionResult, translated map[string]query.TranslatedFilterTarget, disabled []string) query.ColumnInspectionResult {
	if result.Filters == nil {
		result.Filters = map[string]*query.ColumnFilterDef{}
	}
	for name, target := range translated {
		suggestion := result.Filters[name]
		if suggestion == nil {
			continue
		}
		if suggestion.Field == target.Target.Field {
			suggestion.Field = ""
		}
		if suggestion.Nested == target.Nested {
			suggestion.Nested = ""
		}
	}
	for _, name := range disabled {
		result.Filters[name] = &query.ColumnFilterDef{Disabled: true}
	}
	return result
}

// Pages walks the trace index the same way the OpenSearch provider walks a log
// index; only the row shape differs.
func (p openTelemetryProvider) Pages(ctx context.Context, req query.ProviderRequest, page query.PageRequest) iter.Seq2[query.Page, error] {
	return func(yield func(query.Page, error) bool) {
		runtime, err := openTelemetrySearchClient(ctx, req)
		if err != nil {
			yield(query.Page{}, err)
			return
		}
		mapping, err := runtime.mappingRequest(req)
		if err != nil {
			yield(query.Page{}, err)
			return
		}
		mappings, err := resolveOpenSearchMappings(ctx, mapping)
		if err != nil {
			yield(query.Page{}, err)
			return
		}
		walk := openSearchWalk{
			searcher:    runtime.searcher,
			index:       runtime.options.Index,
			paging:      runtime.paging,
			threshold:   runtime.threshold,
			diagnostics: req.Diagnostics,
			sampler:     runtime.sampler,
			build: func(position openSearchPage) (openSearchRequest, error) {
				return buildOpenTelemetryRequest(req, runtime.options, position, mappings)
			},
			mapRows: func(raw opensearch.Response) ([]query.Row, error) {
				rows, err := openTelemetryRows(raw, runtime.options)
				if err != nil {
					return nil, err
				}
				return attachSpanLayout(rows, runtime.options.Layout)
			},
		}
		walk.run(ctx, req, page, yield)
	}
}

func openTelemetryRows(result opensearch.Response, options OpenTelemetryOptions) ([]query.Row, error) {
	rows := openSearchRows(result)
	for index, document := range rows {
		row, err := openTelemetryRow(document, options)
		if err != nil {
			return nil, fmt.Errorf("span %s/%s: %w", document["source_index"], document["source_id"], err)
		}
		rows[index] = row
	}
	return rows, nil
}

func (r openTelemetryRuntime) mappingRequest(req query.ProviderRequest) (openSearchMappingRequest, error) {
	search, err := openTelemetrySearch(r.options)
	if err != nil {
		return openSearchMappingRequest{}, err
	}
	return openSearchMappingRequest{
		Searcher: r.searcher, Index: r.options.Index, Search: &search, Request: req,
		Build: func(mappings openSearchMappings) (openSearchRequest, error) {
			return buildOpenTelemetryRequest(req, r.options, openSearchPage{}, mappings)
		},
	}, nil
}

func openTelemetrySearchClient(ctx context.Context, req query.ProviderRequest) (openTelemetryRuntime, error) {
	if req.Connection == "" {
		return openTelemetryRuntime{}, fmt.Errorf("opentelemetry connection is required")
	}
	options, err := providerkit.DecodeOptions[OpenTelemetryOptions](req.Options)
	if err != nil {
		return openTelemetryRuntime{}, err
	}
	// options.params was the ad-hoc predecessor of options.search. Decoding is
	// lenient, so a profile that still carries it would otherwise lose every
	// filter it declares without a word.
	if _, legacy := req.Options["params"]; legacy {
		return openTelemetryRuntime{}, fmt.Errorf(
			"provider.options.params has been replaced by provider.options.search; re-import the profile to migrate it")
	}
	options.RawRows = req.RawRows || req.Search != nil
	outer, nested, err := openTelemetryConnections(ctx, req.Connection)
	if err != nil {
		return openTelemetryRuntime{}, err
	}
	runtime, err := openSearchClientForConnection(ctx, nested)
	if err != nil {
		return openTelemetryRuntime{}, err
	}
	policy, err := resolveOpenSearchPagingPolicy(nested, options.OpenSearchPagingOptions)
	if err != nil {
		return openTelemetryRuntime{}, err
	}
	// The request's options win, then the opentelemetry connection's own
	// properties, then those of the OpenSearch connection it wraps.
	if req.Options["index"] == nil {
		options.Index = ConnectionProperty("index", outer, nested)
	}
	if req.Options["format"] == nil {
		options.Format = ConnectionProperty("format", outer, nested)
		if err := options.Validate(); err != nil {
			return openTelemetryRuntime{}, fmt.Errorf("connection %q: %w", req.Connection, err)
		}
	}
	options.withDefaults()
	spanLayout := ConnectionProperty("span_layout", outer, nested)
	options.Layout, err = resolveSpanLayout(ctx, runtime.searcher, options.Index, req, spanLayout)
	if err != nil {
		return openTelemetryRuntime{}, err
	}
	return openTelemetryRuntime{searcher: runtime.searcher, sampler: runtime.sampler, options: options, paging: policy.mode, threshold: policy.threshold, spanLayout: spanLayout}, nil
}

// openTelemetryConnections hydrates reference and the search connection holding
// its spans: the nested one an opentelemetry connection names, or the connection
// itself when it is OpenSearch or Elasticsearch.
func openTelemetryConnections(ctx context.Context, reference string) (outer, nested *models.Connection, err error) {
	outer, err = ctx.HydrateConnectionByURL(reference)
	if err != nil {
		return nil, nil, fmt.Errorf("hydrate opentelemetry connection %q: %w", reference, err)
	}
	if outer == nil {
		return nil, nil, fmt.Errorf("trace connection %q not found", reference)
	}
	if outer.Type == models.ConnectionTypeOpenSearch || outer.Type == models.ConnectionTypeElasticSearch {
		return outer, outer, nil
	}
	wrapper, err := dbconnection.NewOpenTelemetry(outer)
	if err != nil {
		return nil, nil, err
	}
	nested, err = wrapper.ResolveOpenSearch(ctx)
	return outer, nested, err
}

// ConnectionProperty is a trace connection's own property, else that of the
// connection holding its spans.
func ConnectionProperty(key string, outer, nested *models.Connection) string {
	if value := outer.Properties[key]; value != "" {
		return value
	}
	return nested.Properties[key]
}

// SpanLayoutRequest names the index whose span layout is resolved: the one an
// opentelemetry read of Connection with Options would search.
type SpanLayoutRequest struct {
	// Connection is an opentelemetry, opensearch or elasticsearch connection
	// reference.
	Connection string
	// Options are the opentelemetry provider's options; their index wins over
	// the connection's.
	Options map[string]any
	// Spans are a profile's span mappings, which override the discovered fields.
	Spans query.SpanMappings
	// Refresh re-reads the index mapping instead of the cached inspection.
	Refresh bool
}

// SpanIndex is an index of spans and how they are laid out in it.
type SpanIndex struct {
	Layout layout.Definition
	// Name is the index or pattern searched.
	Name string
	// Address is the cluster's, without credentials.
	Address string
}

// ResolveSpanLayout discovers the span layout of a connection's index: its
// mapped fields, with the connection's span_layout applied as overrides. The
// mapping is read through the OpenSearch inspection memo, so it is cached per
// connection and index, bounded and refreshed by that memo's policy.
func ResolveSpanLayout(ctx context.Context, request SpanLayoutRequest) (SpanIndex, error) {
	runtime, err := openTelemetrySearchClient(ctx, query.ProviderRequest{
		Connection: request.Connection, Options: request.Options, Spans: request.Spans,
		// Only a canonical search resolves the layout as the client opens.
		Search: &esdsl.Search{}, Inspection: query.InspectionOptions{Refresh: request.Refresh},
	})
	if err != nil {
		return SpanIndex{}, err
	}
	return SpanIndex{Layout: *runtime.options.Layout, Name: runtime.options.Index, Address: runtime.searcher.Address()}, nil
}

// SpanLayoutSource is an index whose span layout is read through a searcher
// already open on its cluster. Overrides is a connection's span_layout property.
type SpanLayoutSource struct {
	Searcher  *opensearch.Searcher
	Index     string
	Overrides string
	Refresh   bool
}

// DiscoverSpanLayout is ResolveSpanLayout for a caller that already holds the
// connection open, and so need not resolve its credentials again.
func DiscoverSpanLayout(ctx context.Context, source SpanLayoutSource) (layout.Definition, error) {
	overrides, err := decodeSpanLayout(source.Overrides)
	if err != nil {
		return layout.Definition{}, err
	}
	return discoverSpanLayout(ctx, spanLayoutSource{searcher: source.Searcher, index: source.Index, refresh: source.Refresh}, overrides)
}

// Validate refuses a format the provider cannot shape rows from; empty is flat.
func (options OpenTelemetryOptions) Validate() error {
	if _, err := openSearchLimit(string(options.Limit)); err != nil {
		return err
	}
	if err := span.ValidateUnwrap(options.Unwrap); err != nil {
		return err
	}
	switch options.Format {
	case "", "flat", "jaeger":
		return nil
	}
	return fmt.Errorf("unsupported opentelemetry format %q", options.Format)
}

func (options *OpenTelemetryOptions) withDefaults() {
	if options.Index == "" {
		options.Index = "otel-traces-*"
	}
	if options.DateField == "" {
		options.DateField = "@timestamp"
	}
}
