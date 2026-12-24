package tracequery

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/flanksource/commons-db/otel/span/layout"
	"github.com/flanksource/commons-db/query/esdsl"
)

// derivedServiceAttribute is the resource attribute normalization sets from a
// span's service field, which no attribute source holds.
const derivedServiceAttribute = "service.name"

// condition is what one span meets for f, compiled through the index's span
// layout so a nested tag list and tag fields read alike, or nil when f is
// empty. It fails on a filter the index cannot answer exactly.
func (f SpanFilter) condition(definition layout.Definition) (*esdsl.Condition, error) {
	conditions := []esdsl.Condition{}
	add := func(occur esdsl.Occur, condition esdsl.Condition, err error) error {
		condition.Occur = occur
		conditions = append(conditions, condition)
		return err
	}
	included := f.Attributes.includedByKey()
	for _, key := range slices.Sorted(maps.Keys(included)) {
		condition, err := anyAttribute(definition, included[key])
		if err := add("", condition, err); err != nil {
			return nil, err
		}
	}
	if excluded := f.Attributes.values(Exclude); len(excluded) > 0 {
		condition, err := anyAttribute(definition, excluded)
		if err := add(esdsl.OccurMustNot, condition, err); err != nil {
			return nil, err
		}
	}
	for _, field := range []struct {
		column string
		modes  Modes
	}{{serviceColumn, f.Services}, {operationColumn, f.Operations}} {
		for mode, occur := range map[Mode]esdsl.Occur{Include: "", Exclude: esdsl.OccurMustNot} {
			if values := field.modes.values(mode); len(values) > 0 {
				name, err := keywordField(definition, field.column)
				slices.Sort(values)
				if err := add(occur, termsCondition(name, values), err); err != nil {
					return nil, err
				}
			}
		}
	}
	for status, occur := range map[string]esdsl.Occur{"error": esdsl.OccurMustNot, "ok": ""} {
		if !f.Statuses.pass(func(value string) bool { return value == status }) {
			condition, err := errorCondition(definition)
			if err := add(occur, condition, err); err != nil {
				return nil, err
			}
		}
	}
	if f.MinDuration != "" || f.MaxDuration != "" {
		condition, err := durationCondition(definition, f)
		if err := add("", condition, err); err != nil {
			return nil, err
		}
	}
	if len(conditions) == 0 {
		return nil, nil
	}
	return &esdsl.Condition{Op: esdsl.OpBool, Conditions: conditions}, nil
}

// anyAttribute is any of exprs on a span or resource attribute.
func anyAttribute(definition layout.Definition, exprs []string) (esdsl.Condition, error) {
	should := []esdsl.Condition{}
	for _, expr := range slices.Sorted(slices.Values(exprs)) {
		op, key, value := attributeOperator(expr)
		values := []string{value}
		if op == esdsl.OpExists {
			values = nil
		}
		if _, mapped := definition.Fields[serviceColumn]; mapped && key == derivedServiceAttribute {
			condition, err := serviceNameCondition(definition, op, values)
			if err != nil {
				return esdsl.Condition{}, err
			}
			should = append(should, condition.Conditions...)
			continue
		}
		condition, err := definition.AttributeCondition(key, op, values...)
		if err != nil {
			return esdsl.Condition{}, fmt.Errorf("the index cannot filter on %q: %w", expr, err)
		}
		should = append(should, condition.Conditions...)
	}
	return esdsl.Condition{Op: esdsl.OpBool, Conditions: should}, nil
}

// attributeOperator reads expr as attributeMatches does: a bare key is
// presence, key=value an exact value, and * in the value a wildcard.
func attributeOperator(expr string) (op esdsl.Operator, key, value string) {
	key, want, hasValue := strings.Cut(expr, "=")
	key, want = strings.TrimSpace(key), strings.TrimSpace(want)
	star := strings.Index(want, "*")
	switch {
	case !hasValue:
		return esdsl.OpExists, key, ""
	case star < 0:
		return esdsl.OpTerm, key, want
	case star > 0 && star == len(want)-1:
		return esdsl.OpPrefix, key, strings.TrimSuffix(want, "*")
	default:
		// OpenSearch's wildcards also read ? and \, which are literal here.
		return esdsl.OpWildcard, key, strings.NewReplacer(`\`, `\\`, `?`, `\?`).Replace(want)
	}
}

// serviceNameCondition is op on service.name: the span attribute, or else the
// span's service, which normalization sets the resource attribute from.
func serviceNameCondition(definition layout.Definition, op esdsl.Operator, values []string) (esdsl.Condition, error) {
	field, err := keywordField(definition, serviceColumn)
	if err != nil {
		return esdsl.Condition{}, err
	}
	service := esdsl.Condition{Op: op, Field: field}
	if len(values) > 0 {
		service.Value = esdsl.Literal(values[0])
	}
	attribute, err := definition.AttributeSource("attributes."+derivedServiceAttribute, op, values...)
	if err != nil {
		return esdsl.Condition{}, err
	}
	return layout.FirstOf(attribute, layout.ValueSource{Matches: []esdsl.Condition{service}}), nil
}

// errorSpellings are the texts span normalization reads as a failed span, in
// any case.
var errorSpellings = []string{"2", "error", "status_code_2", "status_code_error", "status_code_true", "true"}

// statusAttributes are the tags a span's status is normalized from, first to
// last.
var statusAttributes = []string{"attributes.status.code", "attributes.status", "attributes.error", "attributes.otel.status_code"}

// errorCondition is a failed span: one the first of statusAttributes to hold a
// value says failed. The status field is read just before the tag of its name,
// or before them all when it has another.
func errorCondition(definition layout.Definition) (esdsl.Condition, error) {
	sources, own, place := []layout.ValueSource{}, []layout.ValueSource{}, 0
	if field, mapped := definition.Fields["status"]; mapped {
		source := layout.ValueSource{Holds: []esdsl.Condition{{Op: esdsl.OpExists, Field: field.Source}}}
		if value, ok := field.Values["error"]; ok {
			source.Matches = []esdsl.Condition{{Op: esdsl.OpTerm, Field: field.Source, Value: esdsl.Literal(value)}}
		} else if field.Type == "boolean" {
			source.Matches = []esdsl.Condition{{Op: esdsl.OpTerm, Field: field.Source, Value: esdsl.Literal(true)}}
		} else if name, err := keywordField(definition, "status"); err == nil {
			source.Matches = []esdsl.Condition{termsCondition(name, errorSpellings)}
		} else {
			return esdsl.Condition{}, err
		}
		own = append(own, source)
		name := strings.ReplaceAll(strings.TrimPrefix(field.Source, "tag."), "@", ".")
		place = max(0, slices.Index(statusAttributes, "attributes."+name))
	}
	// status is an object, which holds no value, where status.code is a field.
	definition.Fields = maps.Clone(definition.Fields)
	maps.DeleteFunc(definition.Fields, func(_ string, field layout.Field) bool { return field.Type == "object" })
	for _, canonical := range statusAttributes {
		source, err := definition.AttributeSource(canonical, esdsl.OpTerms, errorSpellings...)
		if err != nil {
			return esdsl.Condition{}, fmt.Errorf("the index cannot filter on span status: %w", err)
		}
		sources = append(sources, source)
	}
	sources = slices.Insert(sources, place, own...)
	if !slices.ContainsFunc(sources, func(source layout.ValueSource) bool { return len(source.Matches) > 0 }) {
		return esdsl.Condition{}, fmt.Errorf("the index holds no span status to filter on")
	}
	return definition.IgnoringCase(layout.FirstOf(sources...)), nil
}

func durationCondition(definition layout.Definition, f SpanFilter) (esdsl.Condition, error) {
	condition := esdsl.Condition{Op: esdsl.OpRange, Field: "duration_ms"}
	for _, bound := range []struct {
		value string
		into  **esdsl.Value
	}{{f.MinDuration, &condition.Gte}, {f.MaxDuration, &condition.Lte}} {
		if bound.value == "" {
			continue
		}
		ms, err := duration(bound.value)
		if err != nil {
			return condition, err
		}
		*bound.into = esdsl.Literal(ms)
	}
	search, err := definition.TranslateSearch(esdsl.Search{Query: &condition}, layout.ToSource)
	if err != nil {
		return condition, fmt.Errorf("the index cannot filter on span duration: %w", err)
	}
	return *search.Query, nil
}

// keywordField is the field an exact terms condition on canonical reads. It
// fails when the layout does not map it to a keyword.
func keywordField(definition layout.Definition, canonical string) (string, error) {
	field, ok := definition.Fields[canonical]
	if !ok || field.Type != "keyword" && field.Query == "" {
		return "", fmt.Errorf("the index cannot filter on %s: it maps no keyword field for it", canonical)
	}
	return definition.SourceField(canonical)
}

func termsCondition(field string, values []string) esdsl.Condition {
	literals := make([]esdsl.Value, len(values))
	for i, value := range values {
		literals[i] = *esdsl.Literal(value)
	}
	return esdsl.Condition{Op: esdsl.OpTerms, Field: field, Values: literals}
}
