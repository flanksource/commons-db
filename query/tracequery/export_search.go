package tracequery

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/flanksource/commons-db/query"
)

// searchExportFormats are what the traces a search lists are downloaded as. A
// host registers clicky's excel formatter to serve that one.
var searchExportFormats = map[string]exportFormat{
	"json":     exportFormats["json"],
	"csv":      {"csv", "text/csv; charset=utf-8", "csv"},
	"excel":    {"excel", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", "xlsx"},
	"markdown": exportFormats["markdown"],
	"html":     exportFormats["html"],
}

var searchColumns = []query.ColumnDef{
	{Name: "startedAt", Type: query.ColumnTypeDateTime}, {Name: "operation"}, {Name: "durationMs", Type: query.ColumnTypeNumber},
	{Name: "spanCount", Type: query.ColumnTypeNumber}, {Name: "errors", Type: query.ColumnTypeNumber}, {Name: "service"}, {Name: "services"},
	{Name: "scope"}, {Name: "traceId"}, {Name: "tags"}, {Name: "processTags"},
}

// Export renders already loaded trace summaries.
func (r SearchResult) Export(format string) (string, error) {

	if format == "json" {
		data, err := json.MarshalIndent(r.Traces, "", "  ")
		return string(data), err
	}
	rows := make([]query.Row, len(r.Traces))
	for i, trace := range r.Traces {
		rows[i] = searchRow(trace)
	}
	return (&query.Result{Rows: rows}).Render(searchColumns, searchExportFormats[format].render)
}
func searchRow(trace Summary) query.Row {
	return query.Row{
		"startedAt": trace.StartedAt, "operation": trace.Operation, "durationMs": trace.DurationMs, "spanCount": trace.SpanCount, "errors": trace.Errors,
		"service": trace.Service, "services": strings.Join(trace.Services, "; "), "scope": trace.Scope, "traceId": trace.TraceID,
		"tags": tagText(trace.Tags), "processTags": tagText(trace.ProcessTags),
	}
}

func tagText(tags map[string]string) string {
	pairs := make([]string, 0, len(tags))
	for _, key := range slices.Sorted(maps.Keys(tags)) {
		pairs = append(pairs, key+"="+tags[key])
	}
	return strings.Join(pairs, "; ")
}

func writeSearchExport(w http.ResponseWriter, result SearchResult, name string) {
	content, err := result.Export(name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	writeDownload(w, searchExportFormats[name], "traces", content)
}
