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
		if slices.Contains(fixed, name) {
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
		{"__lookup", "string", "filters: answer with the values __lookup_filter offers instead of searching"},
		{"__lookup_filter", "string", "services, operations, attributes or attribute:<key>"},
		{"__lookup_q", "string", "Keep the values containing this"},
		{"__group", "integer", "The span filter it belongs to: 0 for the request's own, or its place in and"},
	} {
		parameters = append(parameters, rpc.OpenAPIParameter{Name: parameter.name, In: "query", Schema: &rpc.OpenAPISchema{Type: parameter.kind, Description: parameter.description}})
	}
	return parameters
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
