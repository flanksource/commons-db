package processor

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/flanksource/commons-db/query"
)

// celEditorComponent mirrors query/schema's marker for a CEL-valued field, so
// the form offers the expression editor rather than a bare input.
const celEditorComponent = "cel-editor"

// configSchema is a processor's config schema. Its properties must name exactly
// the JSON fields of config, the struct the processor decodes into: a key the
// struct lacks decodes into nothing, and a field the schema lacks cannot be set
// from the form. Either drift panics when the profile schema is generated.
func configSchema(config any, title, description string, properties map[string]any) map[string]any {
	fields := jsonFields(reflect.TypeOf(config))
	keys := slices.Sorted(maps.Keys(properties))
	if !slices.Equal(fields, keys) {
		panic(fmt.Sprintf("%T config schema declares %v but the struct decodes %v", config, keys, fields))
	}
	return map[string]any{
		"type": "object", "title": title, "description": description,
		"x-columns": 2, "properties": properties,
	}
}

func jsonFields(t reflect.Type) []string {
	fields := make([]string, 0, t.NumField())
	for i := range t.NumField() {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		if name == "" || name == "-" {
			panic(fmt.Sprintf("%s.%s has no JSON name, so no config key can set it", t, t.Field(i).Name))
		}
		fields = append(fields, name)
	}
	slices.Sort(fields)
	return fields
}

func stringField(title, description string, order int) map[string]any {
	return map[string]any{"type": "string", "title": title, "description": description, "x-clicky-order": order}
}

func columnsField(title, description string, order int) map[string]any {
	return map[string]any{
		"type": "array", "items": map[string]any{"type": "string"},
		"title": title, "description": description, "x-clicky-order": order,
	}
}

func enumField(title, description string, order int, labels map[string]string, values ...string) map[string]any {
	field := stringField(title, description, order)
	field["enum"] = values
	field["x-enum-labels"] = labels
	field["x-enum-display"] = "segmented"
	return field
}

func limitField(description string, order int) map[string]any {
	return map[string]any{"type": "integer", "minimum": 0, "title": "Max", "description": description, "x-clicky-order": order}
}

func celField(title, description string, scope query.ExpressionScope, order int) map[string]any {
	field := stringField(title, description, order)
	field["x-clicky-component"] = celEditorComponent
	field["x-clicky-cel-scope"] = string(scope)
	field["x-col-span"] = "full"
	return field
}

// celMapField is `set`: column name to a CEL expression over the batch scope.
func celMapField(description string, order int) map[string]any {
	return map[string]any{
		"type": "object", "title": "Set", "description": description,
		"x-clicky-order": order, "x-col-span": "full",
		"additionalProperties": map[string]any{
			"type": "string", "x-clicky-component": celEditorComponent,
			"x-clicky-cel-scope": string(query.ScopeBatch),
		},
	}
}

// mergeFields are the settings cel.batch and cel.dedupe share through merger:
// which row survives, the gate, and what the merged row becomes.
func mergeFields(order int) map[string]any {
	return map[string]any{
		"keep": enumField("Keep", "Row the merged row is built from; blank keeps the first", order,
			map[string]string{KeepFirst: "First", KeepLast: "Last"}, KeepFirst, KeepLast),
		"when": celField("When", "Merges only the groups this predicate accepts; the rest pass through as they arrived",
			query.ScopeBatch, order+1),
		"set": celMapField("Columns assigned on the merged row, each a CEL expression over batch, first, last, count and row; "+
			"iterate the batch with dyn(batch).map(...)", order+2),
		"emit": celField("Emit", "Replaces set: one CEL expression returning the list of rows the group becomes",
			query.ScopeBatch, order+3),
	}
}
