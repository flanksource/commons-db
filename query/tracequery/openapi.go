package tracequery

import (
	"strings"

	"maps"
	"slices"

	"github.com/flanksource/clicky/rpc"
)

// QueryParameters documents what Handler reads from the query, but for the
// request fields a host fixes itself. With lookup it adds those that ask what a
// filter offers instead of searching.
func QueryParameters(lookup bool, fixed ...string) []rpc.OpenAPIParameter {
	parameters := []rpc.OpenAPIParameter{}
	properties := rpc.SchemaForStruct(Request{}).Properties
	for _, name := range slices.Sorted(maps.Keys(properties)) {
		schema := properties[name]
		if slices.Contains(fixed, name) || (!lookup && name == "continuationToken") {
			continue
		}
		switch schema.Type {
		case "object":
			schema = &rpc.OpenAPISchema{Type: "string", Description: "JSON object mapping values to include or exclude"}
		case "array":
			schema = &rpc.OpenAPISchema{Type: "string", Description: "JSON array of further span filters, each with services, operations, statuses, attributes, minDuration and maxDuration"}
		}
		parameters = append(parameters, rpc.OpenAPIParameter{Name: name, In: "query", Schema: schema})
	}
	if !lookup {
		return parameters
	}
	for _, parameter := range []struct{ name, kind, description string }{
		{"scope", "string", "all exports every matching trace independently of the interactive cursor"},
		{"__lookup", "string", "filters: answer with the values __lookup_filter offers instead of searching"},
		{"__lookup_filter", "string", "services, operations, attributes or attribute:<key>"},
		{"__lookup_q", "string", "Keep the values containing this"},
		{"__group", "integer", "The span filter it belongs to: 0 for the request's own, or its place in and"},
	} {
		parameters = append(parameters, rpc.OpenAPIParameter{Name: parameter.name, In: "query", Schema: &rpc.OpenAPISchema{Type: parameter.kind, Description: parameter.description}})
	}
	return append(parameters, exportParameter("Download the traces found as a file in this format instead", searchExportFormats))
}

func LoadedExportOperation(tag string, params ...rpc.OpenAPIParameter) rpc.OpenAPIOperation {
	format := exportParameter("Download format", searchExportFormats)
	format.Required = true
	scope := rpc.OpenAPIParameter{Name: "scope", In: "query", Required: true, Schema: &rpc.OpenAPISchema{Type: "string", Enum: []any{"loaded"}}}
	rows := &rpc.OpenAPISchema{Type: "array", Items: rpc.SchemaForStruct(Summary{})}
	return rpc.OpenAPIOperation{
		Tags: []string{tag}, Summary: "Export loaded trace summaries in display order",
		Parameters:  append(params, scope, format),
		RequestBody: &rpc.OpenAPIRequestBody{Required: true, Content: map[string]rpc.OpenAPIMediaType{"application/json": {Schema: rows}}},
		Responses:   map[string]rpc.OpenAPIResponse{"200": {Description: "Trace download"}, "400": {Description: "Invalid summaries or format"}},
	}
}

// DetailResponse documents an opened trace: its Detail, or the file
// ExportParameter asks for.
func DetailResponse(description string) rpc.OpenAPIResponse {
	content := map[string]rpc.OpenAPIMediaType{}
	for _, format := range exportFormats {
		mime, _, _ := strings.Cut(format.mime, ";")
		schema := &rpc.OpenAPISchema{Type: "string"}
		if mime == "application/pdf" {
			schema.Format = "binary"
		}
		content[mime] = rpc.OpenAPIMediaType{Schema: schema}
	}
	content["application/json"] = rpc.OpenAPIMediaType{Schema: rpc.SchemaForStruct(Detail{})}
	return rpc.OpenAPIResponse{Description: description, Content: content}
}
