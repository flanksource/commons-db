package connections

import (
	"github.com/flanksource/clicky/rpc"
	"github.com/flanksource/commons-db/query/tracequery"
)

func addBrowserTracePaths(spec *rpc.OpenAPISpec) {
	if spec.Paths == nil {
		spec.Paths = map[string]rpc.OpenAPIPath{}
	}
	spec.Paths["/api/v1/connection/{id}/browser/explain"] = rpc.OpenAPIPath{"post": {
		Summary: "Estimate a SQL Server execution plan without executing the statement", Tags: []string{"Connections"},
		Parameters:  []rpc.OpenAPIParameter{{Name: "id", In: "path", Required: true, Schema: &rpc.OpenAPISchema{Type: "string"}}},
		RequestBody: &rpc.OpenAPIRequestBody{Required: true, Content: map[string]rpc.OpenAPIMediaType{"application/json": {Schema: rpc.SchemaForStruct(explainRequest{})}}},
		Responses:   map[string]rpc.OpenAPIResponse{"200": {Description: "Estimated XML plan and operator tree", Content: map[string]rpc.OpenAPIMediaType{"application/json": {Schema: rpc.SchemaForStruct(estimatedPlan{})}}}, "400": {Description: "Invalid SQL Server plan request"}, "404": {Description: "Unknown connection"}, "502": {Description: "Malformed plan"}},
	}}
	for suffix, response := range map[string]rpc.OpenAPIResponse{
		"":           {Description: "Trace result", Content: map[string]rpc.OpenAPIMediaType{"application/json": {Schema: rpc.SchemaForStruct(tracequery.SearchResult{})}}},
		"/{traceId}": tracequery.DetailResponse("Trace result"),
	} {
		params := []rpc.OpenAPIParameter{{Name: "id", In: "path", Required: true, Schema: &rpc.OpenAPISchema{Type: "string"}}}
		params = append(params, tracequery.QueryParameters(suffix == "", "source", "run")...)
		if suffix != "" {
			params = append(params, tracequery.ExportParameter(), rpc.OpenAPIParameter{Name: "traceId", In: "path", Required: true, Schema: &rpc.OpenAPISchema{Type: "string"}})
		}
		spec.Paths["/api/v1/connection/{id}/browser/traces"+suffix] = rpc.OpenAPIPath{"get": {Summary: "Search or inspect OpenSearch traces", Tags: []string{"Connections"}, Parameters: params, Responses: map[string]rpc.OpenAPIResponse{"200": response, "400": {Description: "Invalid trace query or unavailable source"}, "404": {Description: "Connection or trace not found"}}}}
		if suffix == "" {
			spec.Paths["/api/v1/connection/{id}/browser/traces"]["post"] = tracequery.LoadedExportOperation("Connections", params[0])
		}
	}
}
