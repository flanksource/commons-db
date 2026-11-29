package query

import (
	"fmt"
	"strings"
)

// FilterTargetTranslator is an optional Provider capability: it maps a path into
// the row the provider hands back to the backend selection that row was read
// from.
//
// A column reads the row after the provider has reshaped it — tag lists turned
// into objects, JSON text decoded, a span normalized to canonical names — so the
// path a column names is not always a field the backend stores. Filtering by it
// verbatim compiles a clause on a field that does not exist, and matches nothing
// without a word. The provider is the only party that knows the reshaping, so it
// answers the reverse question, and every consumer of a column's backend field
// (filter bindings, value lookups, sort bindings) asks it through
// translateColumnTarget.
type FilterTargetTranslator interface {
	TranslateFilterTarget(config ProviderConfig, target JSONPathFilterTarget) (TranslatedFilterTarget, error)
}

// TranslatedFilterTarget is the backend selection a row path came from.
type TranslatedFilterTarget struct {
	// Target is the backend field, and the entry constants when it lives in one
	// entry of a repeated field.
	Target JSONPathFilterTarget

	// Nested is the container the provider knows Target must be selected inside.
	// It is the provider's own claim, made where its pre-processing defines the
	// shape — an unwrapped key/value list is matched key and value on one entry —
	// so the author need not repeat it as filter.nested.
	Nested string

	// Unfilterable is why the row path has no backend field, empty when it has
	// one. Filtering happens at the backend or not at all, so a value that only
	// exists after the row was read offers no filter.
	Unfilterable string
}

// translateColumnTarget maps an inferred target through the row pre-processing
// its profile applies.
//
// A canonical search reads canonical names that the span layout translates in
// the compiled body, so only the row-key spelling is rewritten here. Otherwise
// the profile's own span mappings apply first, then the provider's translation
// of whatever document field they settle on.
func translateColumnTarget(profile Profile, target JSONPathFilterTarget) (TranslatedFilterTarget, error) {
	if profile.Search != nil {
		target.Field = canonicalSearchField(target.Field)
		return TranslatedFilterTarget{Target: target}, nil
	}
	if mapping, ok := profile.Spans[canonicalSpanMappings[target.Field]]; ok && target.Container == "" {
		if mapping.CEL != "" || mapping.JSONPath != "" {
			return TranslatedFilterTarget{Unfilterable: fmt.Sprintf("span mapping %q is computed", target.Field)}, nil
		}
		target.Field = mapping.Source
	}
	provider, err := GetProvider(profile.Provider.Type)
	if err != nil {
		// An unregistered provider runs nothing, so it has no pre-processing to
		// reverse; it is reported where the profile is executed.
		return TranslatedFilterTarget{Target: target}, nil
	}
	translator, ok := provider.(FilterTargetTranslator)
	if !ok {
		return TranslatedFilterTarget{Target: target}, nil
	}
	translated, err := translator.TranslateFilterTarget(profile.Provider, target)
	if err != nil {
		return TranslatedFilterTarget{}, fmt.Errorf("translate filter target %q: %w", target.Field, err)
	}
	return translated, nil
}

// canonicalSpanMappings names the SpanMappings entry each canonical row column
// is read through.
var canonicalSpanMappings = map[string]string{
	"timestamp": "startedAt", "trace_id": "traceId", "span_id": "spanId", "parent_id": "parentId",
	"duration_ms": "durationMs", "service": "service", "operation": "operation", "status": "status", "kind": "kind",
}

func canonicalSearchField(field string) string {
	if suffix, ok := strings.CutPrefix(field, "_span_attributes."); ok {
		return "attributes." + suffix
	}
	if suffix, ok := strings.CutPrefix(field, "_resource."); ok {
		return "resource." + suffix
	}
	return field
}

// translateParamField translates the row path a param's field names. The author
// named it, so a path with no backend field behind it is an error rather than a
// missing filter.
func translateParamField(profile Profile, param, field string) (TranslatedFilterTarget, error) {
	translated, err := translateColumnTarget(profile, JSONPathFilterTarget{Field: field})
	if err != nil {
		return TranslatedFilterTarget{}, fmt.Errorf("param %q: %w", param, err)
	}
	if translated.Unfilterable != "" {
		return TranslatedFilterTarget{}, fmt.Errorf("param %q field %q cannot be filtered: %s", param, field, translated.Unfilterable)
	}
	return translated, nil
}

// unfilterableColumn reports a column whose row path has no backend field: an
// error when the author asked for a filter, and no filter otherwise.
func unfilterableColumn(column ColumnDef, reason string) error {
	if column.Filter == nil {
		return nil
	}
	return fmt.Errorf("column %q cannot be filtered: %s; declare filter.field to name the backend field or set filter.disabled", column.Name, reason)
}
