package tracequery

import (
	"maps"
	"slices"
	"strings"

	"github.com/flanksource/commons-db/otel/span/layout"
	"github.com/flanksource/commons-db/query/esdsl"
)

// derivedServiceAttribute is the resource attribute normalization sets from a
// span's service field, which no attribute source holds.
const derivedServiceAttribute = "service.name"

// pushdown is the condition one span of a matching trace meets: every included
// attribute key and the included services together, as Jaeger searches, or nil
// when there are none. It compiles through the index's span layout, so a nested
// tag list and tag fields read alike. Exclusions, and anything the layout
// cannot match exactly, are left to Search, over the traces found.
func pushdown(r Request, definition layout.Definition, traceIDField string) *esdsl.Condition {
	conditions := []esdsl.Condition{}
	if r.TraceID != "" {
		conditions = append(conditions, termsCondition(traceIDField, []string{r.TraceID}))
	}
	groups := r.Attributes.includedByKey()
	for _, key := range slices.Sorted(maps.Keys(groups)) {
		if key == derivedServiceAttribute {
			continue
		}
		if condition, ok := attributeCondition(definition, groups[key]); ok {
			conditions = append(conditions, condition)
		}
	}
	if services := r.Services.values(Include); len(services) > 0 {
		if field, ok := keywordField(definition, serviceColumn); ok {
			slices.Sort(services)
			conditions = append(conditions, termsCondition(field, services))
		}
	}
	if len(conditions) == 0 {
		return nil
	}
	return &esdsl.Condition{Op: esdsl.OpBool, Conditions: conditions}
}

// attributeCondition is any of exprs on a span or resource attribute, or false
// when one of them has no exact condition in the layout: that key is then
// matched by Search alone, among the traces read for the other filters.
func attributeCondition(definition layout.Definition, exprs []string) (esdsl.Condition, bool) {
	should := []esdsl.Condition{}
	for _, expr := range slices.Sorted(slices.Values(exprs)) {
		op, key, value, ok := attributeOperator(expr)
		if !ok {
			return esdsl.Condition{}, false
		}
		values := []string{value}
		if op == esdsl.OpExists {
			values = nil
		}
		condition, err := definition.AttributeCondition(key, op, values...)
		if err != nil {
			return esdsl.Condition{}, false
		}
		should = append(should, condition.Conditions...)
	}
	return esdsl.Condition{Op: esdsl.OpBool, Conditions: should}, true
}

// attributeOperator reads expr as attributeMatches does: a bare key is
// presence, key=value an exact value and key=prefix* a prefix. Any other
// wildcard is not pushed down.
func attributeOperator(expr string) (op esdsl.Operator, key, value string, ok bool) {
	key, want, hasValue := strings.Cut(expr, "=")
	key, want = strings.TrimSpace(key), strings.TrimSpace(want)
	star := strings.Index(want, "*")
	switch {
	case !hasValue:
		return esdsl.OpExists, key, "", true
	case star < 0:
		return esdsl.OpTerm, key, want, true
	case star > 0 && star == len(want)-1:
		return esdsl.OpPrefix, key, strings.TrimSuffix(want, "*"), true
	default:
		return "", "", "", false
	}
}

// keywordField is the field an exact terms condition on canonical reads, when
// the layout maps it to a keyword.
func keywordField(definition layout.Definition, canonical string) (string, bool) {
	field, ok := definition.Fields[canonical]
	if !ok || field.Type != "keyword" && field.Query == "" {
		return "", false
	}
	name, err := definition.SourceField(canonical)
	return name, err == nil
}

func termsCondition(field string, values []string) esdsl.Condition {
	literals := make([]esdsl.Value, len(values))
	for i, value := range values {
		literals[i] = *esdsl.Literal(value)
	}
	return esdsl.Condition{Op: esdsl.OpTerms, Field: field, Values: literals}
}
