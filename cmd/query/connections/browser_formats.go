package connections

import (
	"context"
	"net/http"
	"time"

	"github.com/flanksource/clicky/rpc"
	opensearchinspect "github.com/flanksource/commons-db/inspect/opensearch"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/providers"
)

// browserFormat is a detected index family and how to start using it: the
// connection properties that point the trace view at spans, or a profile to
// begin a log view from. Nothing is applied by listing it.
type browserFormat struct {
	opensearchinspect.DetectedFormat
	// Current marks the family the connection already names as its index.
	Current bool `json:"current,omitempty"`
	// Problem says why a recognised span index cannot be read as traces.
	Problem    string            `json:"problem,omitempty"`
	Properties map[string]string `json:"properties,omitempty"`
	Profile    map[string]any    `json:"profile,omitempty"`
}

type browserFormats struct {
	Formats        []browserFormat `json:"formats"`
	Truncated      bool            `json:"truncated,omitempty"`
	TruncateReason string          `json:"truncateReason,omitempty"`
}

func (h *connectionBrowserHandler) serveFormats(w http.ResponseWriter, r *http.Request, conn *models.Connection) {
	switch conn.Type {
	case models.ConnectionTypeOpenSearch, models.ConnectionTypeElasticSearch, models.ConnectionTypeOpenTelemetry:
	default:
		http.Error(w, "index formats are detected on OpenSearch connections", http.StatusBadRequest)
		return
	}
	refresh, err := inspectionRefresh(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	formats, err := h.detectFormats(ctx, conn, refresh)
	if err != nil {
		http.Error(w, sanitizeConnectionError(err, conn), http.StatusUnprocessableEntity)
		return
	}
	writeJSON(w, formats)
}

func (h *connectionBrowserHandler) detectFormats(ctx context.Context, conn *models.Connection, refresh bool) (browserFormats, error) {
	requestCtx := h.ctx.Wrap(ctx)
	backend, err := resolveOpenSearchConnection(requestCtx, conn)
	if err != nil {
		return browserFormats{}, err
	}
	searcher, err := h.openSearchSearcher(requestCtx, backend)
	if err != nil {
		return browserFormats{}, err
	}
	inspector, err := opensearchinspect.New(searcher.GetRawClient(), opensearchinspect.Options{CacheKey: searcher.InspectionKey()})
	if err != nil {
		return browserFormats{}, err
	}
	catalog, err := inspector.DetectFormats(ctx, opensearchinspect.TargetRequest{Refresh: refresh})
	if err != nil {
		return browserFormats{}, err
	}
	result := browserFormats{Formats: []browserFormat{}, Truncated: catalog.Truncated, TruncateReason: catalog.TruncateReason}
	index := providers.ConnectionProperty("index", conn, backend)
	spanLayout := providers.ConnectionProperty("span_layout", conn, backend)
	for _, detected := range catalog.Formats {
		format := browserFormat{DetectedFormat: detected, Current: index == detected.Index}
		if detected.Signal == opensearchinspect.SignalTraces {
			format.Properties = map[string]string{"index": detected.Index, "format": traceFormat(detected.Format)}
			if _, err := providers.DiscoverSpanLayout(requestCtx, providers.SpanLayoutSource{
				Searcher: searcher, Index: detected.Index, Overrides: spanLayout, Refresh: refresh,
			}); err != nil {
				format.Problem = sanitizeConnectionError(err, conn)
			}
		} else if conn.Type != models.ConnectionTypeOpenTelemetry {
			format.Profile = logProfileDraft(detected)
		}
		result.Formats = append(result.Formats, format)
	}
	return result, nil
}

// traceFormat is the connection's format property for a detected span store:
// Jaeger's document shape, or one flat document per span.
func traceFormat(format string) string {
	if format == "jaeger" {
		return "jaeger"
	}
	return "flat"
}

// logProfileDraft is a profile listing the family's logs newest first, with
// the namespace, container, pod and level columns it maps.
func logProfileDraft(detected opensearchinspect.DetectedFormat) map[string]any {
	firstField := func(names ...string) string {
		for _, name := range names {
			if _, ok := detected.Fields[name]; ok {
				return name
			}
		}
		return ""
	}
	timeField := firstField("@timestamp", "time", "observedTimestamp", "observedTime")
	search := map[string]any{"timeField": timeField, "query": map[string]any{"op": "match_all"}}
	params := []query.ParamDef{
		{Name: "from", Type: query.ParamTypeDateTime, Role: query.ParamRoleTimeFrom, Default: "now-1h"},
		{Name: "to", Type: query.ParamTypeDateTime, Role: query.ParamRoleTimeTo},
	}
	if namespace := firstField("kubernetes_namespace_name", "kubernetes.namespace_name", "kubernetes.namespace"); namespace != "" {
		params = append(params, query.ParamDef{Name: "namespace", Type: query.ParamTypeList, Field: namespace})
		search["query"] = map[string]any{"op": "terms", "field": namespace, "optional": true, "value": map[string]any{"param": "namespace"}}
	}

	// The log reader names the time and the text of a line itself; a document's
	// `log` field becomes the line's severity.
	timestamp := query.ColumnDef{Name: "timestamp", Type: query.ColumnTypeDateTime}
	if timeField != "@timestamp" {
		timestamp.Name = timeField
	}
	columns := []query.ColumnDef{timestamp}
	for _, column := range []struct {
		label string
		names []string
	}{
		{"Level", []string{"log_level", "log.level", "level", "severityText", "severity_text", "severity.text"}},
		{"Container", []string{"kubernetes_container_name", "kubernetes.container_name", "kubernetes.container.name"}},
		{"Pod", []string{"kubernetes_pod_name", "kubernetes.pod_name", "kubernetes.pod.name"}},
		{"Service", []string{"service.name", "resource.attributes.service.name"}},
	} {
		if name := firstField(column.names...); name != "" {
			columns = append(columns, query.ColumnDef{Name: name, Label: column.label})
		}
	}
	message := query.ColumnDef{Name: "message", Label: "Message", Filter: &query.ColumnFilterDef{Kind: query.ColumnFilterKindText}}
	switch name := firstField("message", "body.text", "body", "log"); name {
	case "message":
	case "log":
		message.Name, message.Filter = "severity", &query.ColumnFilterDef{Disabled: true}
	default:
		message.Name = name
	}
	return map[string]any{
		"provider": map[string]any{"type": "opensearch", "options": map[string]any{"index": detected.Index, "search": search}},
		"render":   "logs",
		"params":   params,
		"columns":  append(columns, message),
	}
}

func addBrowserFormatsPath(spec *rpc.OpenAPISpec) {
	spec.Paths["/api/v1/connection/{id}/browser/formats"] = rpc.OpenAPIPath{"get": {
		Summary: "Detect the known log and trace formats an OpenSearch connection holds", Tags: []string{"Connections"},
		Parameters: []rpc.OpenAPIParameter{
			{Name: "id", In: "path", Required: true, Schema: &rpc.OpenAPISchema{Type: "string"}},
			{Name: "refresh", In: "query", Schema: &rpc.OpenAPISchema{Type: "boolean"}},
		},
		Responses: map[string]rpc.OpenAPIResponse{
			"200": {Description: "Detected formats, the most recently written first", Content: map[string]rpc.OpenAPIMediaType{"application/json": {Schema: rpc.SchemaForStruct(browserFormats{})}}},
			"400": {Description: "Not an OpenSearch connection"},
			"422": {Description: "The cluster could not be inspected"},
		},
	}}
}
