package providers

import (
	"fmt"
	"strings"

	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/esdsl"
)

// rowPathTranslator maps a row path to the document selection it was read from.
// It is the provider's FilterTargetTranslator with its effective options bound.
type rowPathTranslator func(field string) query.TranslatedFilterTarget

// openSearchLeafOperators are the query clauses that take one field as the key
// of their operand.
var openSearchLeafOperators = map[string]bool{
	"term": true, "terms": true, "range": true, "match": true, "match_phrase": true,
	"match_phrase_prefix": true, "prefix": true, "wildcard": true, "regexp": true, "fuzzy": true,
}

// translateCompiledFields moves a compiled specification from row paths to the
// backend: its query clauses, and the param uses its structural params are
// deduplicated by, so a list param bound to a tag drops the include the
// condition already carries and keeps its exclusion on the same entry.
func translateCompiledFields(compiled *esdsl.Compiled, translate rowPathTranslator) error {
	query, err := translateQueryFields(compiled.Body["query"], translate)
	if err != nil {
		return err
	}
	compiled.Body["query"] = query
	for index, use := range compiled.ParamUses {
		target, err := conditionTarget(use.Field, translate)
		if err != nil {
			return err
		}
		compiled.ParamUses[index].Field, compiled.ParamUses[index].Nested, compiled.ParamUses[index].Where =
			target.Target.Field, target.Nested, target.Target.Where
	}
	return nil
}

// translateQueryFields rewrites the field every clause of a compiled query names
// from a row path to the backend selection behind it, the way the span layout
// rewrites a canonical search. A leaf on one entry of a key/value list becomes a
// nested clause pinned to that entry, which is only possible after the
// specification was bound: an optional condition whose param is unset is gone by
// then, and takes its pinned key with it.
//
// An authored nested clause is the backend's own vocabulary and is left alone. A
// field with no backend counterpart fails the request, naming the condition's
// field, rather than compiling a clause on a field the index does not hold.
func translateQueryFields(node any, translate rowPathTranslator) (any, error) {
	clause, ok := node.(map[string]any)
	if !ok || len(clause) != 1 {
		return nil, fmt.Errorf("query clause must contain exactly one operator, got %v", node)
	}
	for op, operand := range clause {
		switch {
		case op == "bool":
			return translateBoolFields(clause, operand, translate)
		case op == "nested", op == "match_all", op == "match_none", op == "ids":
			return clause, nil
		case op == "exists":
			return translateExistsField(operand, translate)
		case openSearchLeafOperators[op]:
			return translateLeafField(op, operand, translate)
		case op == "multi_match", op == "query_string", op == "simple_query_string":
			return translateTextFields(clause, op, operand, translate)
		default:
			return nil, fmt.Errorf("query operator %q names no field that can be translated from the row", op)
		}
	}
	return clause, nil
}

func translateBoolFields(clause map[string]any, operand any, translate rowPathTranslator) (any, error) {
	body, ok := operand.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("bool must be an object")
	}
	for _, occur := range []string{"filter", "must", "should", "must_not"} {
		children, exists := body[occur]
		if !exists {
			continue
		}
		list, isList := children.([]any)
		if !isList {
			list = []any{children}
		}
		translated := make([]any, 0, len(list))
		for _, child := range list {
			mapped, err := translateQueryFields(child, translate)
			if err != nil {
				return nil, err
			}
			translated = append(translated, mapped)
		}
		body[occur] = translated
	}
	return clause, nil
}

func translateLeafField(op string, operand any, translate rowPathTranslator) (any, error) {
	fields, ok := operand.(map[string]any)
	if !ok || len(fields) != 1 {
		return nil, fmt.Errorf("%s requires exactly one field", op)
	}
	for field, value := range fields {
		target, err := conditionTarget(field, translate)
		if err != nil {
			return nil, err
		}
		inner := map[string]any{op: map[string]any{target.Target.Field: value}}
		if target.Nested == "" {
			return inner, nil
		}
		if op == "range" {
			return nil, fmt.Errorf("search condition on %q: a range over the %s entry would compare its keyword value lexically", field, target.Nested)
		}
		return esdsl.NestedClause(target.Nested, append(pinnedEntry(target.Target.Where), inner)), nil
	}
	return nil, fmt.Errorf("empty %s", op)
}

func translateExistsField(operand any, translate rowPathTranslator) (any, error) {
	body, ok := operand.(map[string]any)
	field, named := body["field"].(string)
	if !ok || !named {
		return nil, fmt.Errorf("exists requires a field")
	}
	target, err := conditionTarget(field, translate)
	if err != nil {
		return nil, err
	}
	if target.Nested != "" {
		return esdsl.NestedClause(target.Nested, pinnedEntry(target.Target.Where)), nil
	}
	return map[string]any{"exists": map[string]any{"field": target.Target.Field}}, nil
}

// translateTextFields maps the field list of a multi-field text query. Such a
// query scores one document across its fields, so it has no form inside one
// entry of a list, and a list it reaches into is refused.
func translateTextFields(clause map[string]any, op string, operand any, translate rowPathTranslator) (any, error) {
	body, ok := operand.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s must be an object", op)
	}
	fields, ok := body["fields"].([]any)
	if !ok {
		return nil, fmt.Errorf("%s must name its fields explicitly so each can be translated from the row", op)
	}
	if op != "multi_match" && strings.Contains(fmt.Sprint(body["query"]), ":") {
		return nil, fmt.Errorf("%s embeds field references in its query text, which cannot be translated from the row", op)
	}
	for index, raw := range fields {
		field, ok := raw.(string)
		if !ok {
			return nil, fmt.Errorf("%s field must be a string", op)
		}
		target, err := conditionTarget(field, translate)
		if err != nil {
			return nil, err
		}
		if target.Nested != "" {
			return nil, fmt.Errorf("search condition on %q: %s cannot reach inside one %s entry", field, op, target.Nested)
		}
		fields[index] = target.Target.Field
	}
	return clause, nil
}

func conditionTarget(field string, translate rowPathTranslator) (query.TranslatedFilterTarget, error) {
	target := translate(field)
	if target.Unfilterable != "" {
		return query.TranslatedFilterTarget{}, fmt.Errorf("search condition on %q: %s", field, target.Unfilterable)
	}
	return target, nil
}
