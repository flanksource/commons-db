package providers

import (
	"github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/logs/opensearch"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/esdsl"
)

// SpanSearch exposes a resolved span profile for trace-level snapshot reads.
type SpanSearch struct {
	Searcher *opensearch.Searcher
	Index    string
	Query    any
	options  OpenTelemetryOptions
}

func ResolveSpanSearch(ctx context.Context, req query.ProviderRequest) (SpanSearch, error) {
	runtime, err := openTelemetrySearchClient(ctx, req)
	if err != nil {
		return SpanSearch{}, err
	}
	built, err := buildOpenTelemetryRequest(req, runtime.options, openSearchPage{}, openSearchMappings{})
	if err != nil {
		return SpanSearch{}, err
	}
	return SpanSearch{Searcher: runtime.searcher, Index: runtime.options.Index, Query: built.body["query"], options: runtime.options}, nil
}

func (s SpanSearch) Condition(where *esdsl.Condition) (any, error) {
	source := openSearchValuesSource{Body: map[string]any{"query": s.Query}}
	if err := source.scope(query.FilterValueSearch{FilterValueScope: query.FilterValueScope{Where: where}}, s.options); err != nil {
		return nil, err
	}
	return source.Body["query"], nil
}

func (s SpanSearch) Rows(raw opensearch.Response) ([]query.Row, error) {
	options := s.options
	options.RawRows = false
	for field, target := range map[string]*string{"timestamp": &options.DateField, "trace_id": &options.TraceIDField, "span_id": &options.SpanIDField, "service": &options.ServiceField} {
		if f, ok := options.Layout.Fields[field]; ok {
			*target = f.Source
		}
	}
	return openTelemetryRows(raw, options)
}
