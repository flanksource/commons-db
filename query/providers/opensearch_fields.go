package providers

import (
	"fmt"
	"slices"
	"strings"

	dbcontext "github.com/flanksource/commons-db/context"
	opensearchinspect "github.com/flanksource/commons-db/inspect/opensearch"
	"github.com/flanksource/commons-db/logs/opensearch"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/esdsl"
)

// openSearchMappings is what a request needs to know about how its index maps
// the fields it names. The zero value leaves every name as written.
type openSearchMappings struct {
	time   *esdsl.TimeFieldMapping
	fields opensearchinspect.FieldSet
}

type openSearchMappingRequest struct {
	Searcher *opensearch.Searcher
	Index    string
	Search   *esdsl.Search
	Request  query.ProviderRequest
	// Lookup is the field whose values are being listed, if any.
	Lookup string
	Build  func(openSearchMappings) (openSearchRequest, error)
}

// resolveOpenSearchMappings reads the mapping of the fields a request reads
// whole values from. The names are taken from the request built without it, so
// they are the document fields the search will really name. A canonical search
// has none: its span layout already resolved them.
func resolveOpenSearchMappings(ctx dbcontext.Context, request openSearchMappingRequest) (openSearchMappings, error) {
	var mappings openSearchMappings
	if request.Request.Search != nil {
		return mappings, nil
	}
	var err error
	timeField := ""
	if request.Search != nil {
		timeField = strings.TrimSpace(request.Search.TimeField)
		mappings.time, err = ResolveOpenSearchTimeFieldMapping(ctx, OpenSearchTimeFieldMappingRequest{
			Searcher: request.Searcher, Index: request.Index, Search: *request.Search,
			Params: openSearchParamBindings(request.Request), Inspection: request.Request.Inspection,
		})
		if err != nil {
			return mappings, err
		}
	}
	built, err := request.Build(mappings)
	if err != nil {
		return mappings, err
	}
	names := exactFieldNames(built.body, request)
	names = slices.DeleteFunc(names, func(name string) bool {
		return name == timeField || strings.HasPrefix(name, "_")
	})
	if len(names) == 0 || strings.TrimSpace(request.Index) == "" {
		return mappings, nil
	}
	inspector, err := opensearchinspect.New(request.Searcher.GetRawClient(), opensearchinspect.Options{
		CacheKey: request.Searcher.InspectionKey(),
	})
	if err != nil {
		return mappings, err
	}
	mappingCtx, cancel := ctx.WithTimeout(openSearchTimeMappingTimeout)
	defer cancel()
	catalog, err := inspector.Fields(mappingCtx, opensearchinspect.FieldRequest{
		Target:  openSearchTimeTarget(request.Index),
		Names:   opensearchinspect.ExactFieldNames(names),
		Refresh: request.Request.Inspection.Refresh,
	})
	if err != nil {
		return mappings, fmt.Errorf("inspect the fields searched on %q: %w", request.Index, err)
	}
	mappings.fields = opensearchinspect.NewFieldSet(catalog.Fields)
	return mappings, nil
}

// exactFieldNames is every field the request reads whole values from. A
// hand-written body names its own fields, so only what is added to it counts.
func exactFieldNames(body map[string]any, request openSearchMappingRequest) []string {
	var names []string
	collect := func(field string) string {
		names = append(names, field)
		return field
	}
	if request.Search != nil {
		renameExactFields(body["query"], collect)
	}
	if request.Search != nil || len(request.Request.Order) > 0 {
		renameSortFields(body, collect)
	}
	for _, filter := range request.Request.Filters {
		if filter.Field != "" && filter.Kind.CompilesAs() == query.ColumnFilterKindTerms {
			names = append(names, filter.Field)
		}
	}
	if request.Lookup != "" {
		names = append(names, request.Lookup)
	}
	return names
}

// openSearchExactOperators are the clauses that compare a field's whole value.
var openSearchExactOperators = map[string]bool{
	"term": true, "terms": true, "prefix": true, "wildcard": true, "regexp": true,
}

// resolveExactFields points the exact clauses of a compiled search, and its
// sort, at the fields that hold whole values.
func resolveExactFields(body map[string]any, fields opensearchinspect.FieldSet) {
	renameExactFields(body["query"], exactField(fields))
	renameSortFields(body, exactField(fields))
}

func exactField(fields opensearchinspect.FieldSet) func(string) string {
	return func(name string) string {
		field, _ := fields.Exact(name)
		return field
	}
}

// renameExactFields renames the field of every exact clause under node in
// place. An authored nested clause is the backend's own vocabulary and is left
// alone.
func renameExactFields(node any, rename func(string) string) {
	clause, ok := node.(map[string]any)
	if !ok {
		return
	}
	for op, operand := range clause {
		body, ok := operand.(map[string]any)
		if !ok {
			continue
		}
		switch {
		case op == "bool":
			for _, occur := range []string{"filter", "must", "should", "must_not"} {
				children, isList := body[occur].([]any)
				if !isList {
					children = []any{body[occur]}
				}
				for _, child := range children {
					renameExactFields(child, rename)
				}
			}
		case openSearchExactOperators[op]:
			clause[op] = renameKeys(body, rename)
		}
	}
}

func renameSortFields(body map[string]any, rename func(string) string) {
	order, _ := body["sort"].([]any)
	for index, by := range order {
		if fields, ok := by.(map[string]any); ok {
			order[index] = renameKeys(fields, rename)
		}
	}
}

func renameKeys(fields map[string]any, rename func(string) string) map[string]any {
	renamed := make(map[string]any, len(fields))
	for field, value := range fields {
		// A boosted terms clause carries its boost beside the field.
		if field == "boost" && len(fields) > 1 {
			renamed[field] = value
			continue
		}
		renamed[rename(field)] = value
	}
	return renamed
}
