package httpapi

import (
	"github.com/flanksource/clicky/rpc"
	"github.com/flanksource/commons-db/search"
)

// AddOpenAPI documents the handler mounted at path.
func AddOpenAPI(spec *rpc.OpenAPISpec, path string) {
	if spec.Paths == nil {
		spec.Paths = map[string]rpc.OpenAPIPath{}
	}
	spec.Paths[path] = rpc.OpenAPIPath{"get": {
		Tags: []string{"Search"}, OperationID: "searchReferences", Summary: "Search issues, pull requests and commits",
		Description: "Classifies q (an issue key, a 7-40 character SHA, #12 / PR 12, a pull request or commit URL) and reads what it names live; any text is also matched against the host's known issues, open pull request titles and the scanned branch history. " +
			"Hits are grouped by kind (" + kindList() + "), live lookups first, each kind capped at limit. A kind the caller may not see, or a provider that cannot answer it, is listed in sources with `skipped`; a failing source with `error`, without failing the others.",
		Parameters: []rpc.OpenAPIParameter{
			{Name: "q", In: "query", Required: true, Schema: &rpc.OpenAPISchema{Type: "string"}},
			{Name: "kind", In: "query", Description: "Repeatable or comma-separated; `!kind` excludes", Schema: &rpc.OpenAPISchema{Type: "array", Items: &rpc.OpenAPISchema{Type: "string"}}},
			{Name: "limit", In: "query", Description: "Per kind, at most 100", Schema: &rpc.OpenAPISchema{Type: "integer", Default: 20}},
		},
		Responses: map[string]rpc.OpenAPIResponse{
			"200": {Description: "The hits and every source's outcome", Content: map[string]rpc.OpenAPIMediaType{"application/json": {Schema: rpc.SchemaForStruct(search.Result{})}}},
			"400": {Description: "An unknown kind, a kind both included and excluded, or a bad limit"},
			"500": {Description: "The host could not build the sources"},
		},
	}}
}
