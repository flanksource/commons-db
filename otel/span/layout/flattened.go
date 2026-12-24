package layout

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/flanksource/commons-db/query/esdsl"
)

// FlattenedAttributes maps every canonical name under Prefix to one field: the
// rest of the name, its "." replaced by Separator, under FieldPrefix. Jaeger's
// tags_as_fields writes span tag http.method as tag.http@method.
type FlattenedAttributes struct {
	Prefix      string `json:"prefix"`
	FieldPrefix string `json:"fieldPrefix"`
	Separator   string `json:"separator"`
}

// flattenedAttributeFields are the tag-field objects Jaeger's tags_as_fields
// keeps span and process attributes in.
var flattenedAttributeFields = []FlattenedAttributes{
	{Prefix: "attributes.", FieldPrefix: "tag.", Separator: "@"},
	{Prefix: "resource.", FieldPrefix: "process.tag.", Separator: "@"},
}

// discoverFlattened finds the tag-field objects the index maps, then validates
// any flattened rule declared by the connection layout.
func discoverFlattened(options Discovery) ([]FlattenedAttributes, error) {
	mapsObject := func(rule FlattenedAttributes) bool {
		return options.Fields[strings.TrimSuffix(rule.FieldPrefix, ".")] == "object"
	}
	rules := []FlattenedAttributes{}
	for _, rule := range flattenedAttributeFields {
		if mapsObject(rule) {
			rules = append(rules, rule)
		}
	}
	for _, rule := range options.FlattenedOverrides {
		if rule.Prefix != "attributes." && rule.Prefix != "resource." {
			return nil, fmt.Errorf("flattened layout prefix %q must be %q or %q", rule.Prefix, "attributes.", "resource.")
		}
		if rule.Separator == "" {
			return nil, fmt.Errorf("flattened layout %s requires a separator", rule.Prefix)
		}
		if !strings.HasSuffix(rule.FieldPrefix, ".") || !mapsObject(rule) {
			return nil, fmt.Errorf("flattened layout %s requires field prefix %q to end in \".\" and name an object the index maps", rule.Prefix, rule.FieldPrefix)
		}
		rules = slices.DeleteFunc(rules, func(existing FlattenedAttributes) bool { return existing.Prefix == rule.Prefix })
		rules = append(rules, rule)
	}
	return rules, nil
}

func (d Definition) flattenedRule(canonical string) (FlattenedAttributes, bool) {
	for _, rule := range d.Flattened {
		if strings.HasPrefix(canonical, rule.Prefix) && len(canonical) > len(rule.Prefix) {
			return rule, true
		}
	}
	return FlattenedAttributes{}, false
}

func (rule FlattenedAttributes) field(canonical string) string {
	return rule.FieldPrefix + strings.ReplaceAll(strings.TrimPrefix(canonical, rule.Prefix), ".", rule.Separator)
}

func (f Field) queryField() string {
	if f.Query != "" {
		return f.Query
	}
	return f.Source
}

// AttributeCondition is op on attribute key of a span, or of its resource when
// the span has none, in source fields. OpExists takes no values, OpTerm,
// OpPrefix and OpWildcard one, and OpTerms one or more. It fails when neither
// scope resolves, or when a value condition would land on a field that is not
// an exact keyword.
func (d Definition) AttributeCondition(key string, op esdsl.Operator, values ...string) (esdsl.Condition, error) {
	sources := []ValueSource{}
	for _, scope := range []string{"attributes.", "resource."} {
		source, err := d.AttributeSource(scope+key, op, values...)
		if err != nil {
			return esdsl.Condition{}, err
		}
		sources = append(sources, source)
	}
	if len(sources[0].Holds)+len(sources[1].Holds) == 0 {
		return esdsl.Condition{}, fmt.Errorf("attribute %q has no source field, nested list or flattened rule in this span layout", key)
	}
	if op == esdsl.OpExists {
		return anyOf(slices.Concat(sources[0].Holds, sources[1].Holds)), nil
	}
	return FirstOf(sources...), nil
}

// ValueSource is one source a value is normalized from: the clauses that find
// the value looked for there, any of which may match, and those that find any
// value at all.
type ValueSource struct{ Matches, Holds []esdsl.Condition }

// AttributeSource is op on canonical, attributes.<key> or resource.<key>, in
// each place the layout holds it, none when it holds it nowhere. A value counts
// only where no earlier place has one, as normalization reads it.
func (d Definition) AttributeSource(canonical string, op esdsl.Operator, values ...string) (ValueSource, error) {
	if err := attributeOperands(op, values); err != nil {
		return ValueSource{}, fmt.Errorf("%s: %w", canonical, err)
	}
	places, source := []ValueSource{}, ValueSource{}
	for _, target := range d.attributeTargets(canonical) {
		matches, err := d.targetCondition(canonical, target, op, values)
		if err != nil {
			return ValueSource{}, err
		}
		holds, err := d.targetCondition(canonical, target, esdsl.OpExists, nil)
		if err != nil {
			return ValueSource{}, err
		}
		places = append(places, ValueSource{Matches: []esdsl.Condition{matches}, Holds: []esdsl.Condition{holds}})
		source.Holds = append(source.Holds, holds)
	}
	if source.Matches = source.Holds; op != esdsl.OpExists {
		source.Matches = firstMatches(places)
	}
	return source, nil
}

// FirstOf matches a value read from the first of sources that holds one, as
// normalization reads it: a later source counts only where no earlier one does.
func FirstOf(sources ...ValueSource) esdsl.Condition {
	return anyOf(firstMatches(sources))
}

func firstMatches(sources []ValueSource) []esdsl.Condition {
	should, earlier := []esdsl.Condition{}, []esdsl.Condition{}
	for _, source := range sources {
		if len(earlier) == 0 {
			should = append(should, source.Matches...)
		} else if len(source.Matches) > 0 {
			should = append(should, esdsl.Condition{Op: esdsl.OpBool, Conditions: append([]esdsl.Condition{anyOf(source.Matches)}, earlier...)})
		}
		for _, holds := range source.Holds {
			holds.Occur = esdsl.OccurMustNot
			earlier = append(earlier, holds)
		}
	}
	return should
}

func anyOf(conditions []esdsl.Condition) esdsl.Condition {
	should := slices.Clone(conditions)
	for i := range should {
		should[i].Occur = esdsl.OccurShould
	}
	return esdsl.Condition{Op: esdsl.OpBool, Conditions: should}
}

func attributeOperands(op esdsl.Operator, values []string) error {
	want := map[esdsl.Operator]string{esdsl.OpExists: "no values", esdsl.OpTerm: "one value", esdsl.OpPrefix: "one value", esdsl.OpWildcard: "one value", esdsl.OpTerms: "values"}[op]
	switch {
	case want == "":
		return fmt.Errorf("operator %q has no attribute condition", op)
	case op == esdsl.OpExists && len(values) > 0, (op == esdsl.OpTerm || op == esdsl.OpPrefix || op == esdsl.OpWildcard) && len(values) != 1, op == esdsl.OpTerms && len(values) == 0:
		return fmt.Errorf("operator %q takes %s, not %d", op, want, len(values))
	}
	return nil
}

func (d Definition) targetCondition(canonical string, target Target, op esdsl.Operator, values []string) (esdsl.Condition, error) {
	if err := esdsl.ValidateFieldName(target.Field); err != nil {
		return esdsl.Condition{}, fmt.Errorf("%s: %w", canonical, err)
	}
	// A nested entry holds text, whatever a scalar field beside it is mapped as.
	if target.Nested != "" {
		return nestedCondition(target, op, values), nil
	}
	// A flattened rule with its own separator names a field Discover keys under
	// a different canonical name, so the mapping is found by the field itself.
	field, mapped := d.Fields[canonical]
	if !mapped {
		field, mapped = d.fieldBySource(target.Field)
	}
	if mapped && field.Type == "boolean" && (op == esdsl.OpTerm || op == esdsl.OpTerms) {
		if values = slices.DeleteFunc(slices.Clone(values), func(value string) bool { return value != "true" && value != "false" }); len(values) > 0 {
			return valueCondition(op, target.Field, values), nil
		}
	}
	if mapped && op == esdsl.OpTerms && slices.Contains(integerTypes, field.Type) {
		if values = slices.DeleteFunc(slices.Clone(values), notInteger); len(values) > 0 {
			return valueCondition(op, target.Field, values), nil
		}
	}
	if mapped && op != esdsl.OpExists && field.Type != "keyword" && field.Query == "" {
		return esdsl.Condition{}, fmt.Errorf("%s is mapped as %s; only a keyword field takes an exact %s condition", canonical, field.Type, op)
	}
	// A text field is matched exactly through its keyword subfield.
	if mapped {
		target.Field = field.queryField()
	}
	return valueCondition(op, target.Field, values), nil
}

// integerTypes are the mapped types a term matches as a whole number.
var integerTypes = []string{"long", "integer", "short", "byte"}

func notInteger(value string) bool {
	_, err := strconv.ParseInt(value, 10, 64)
	return err != nil
}

func nestedCondition(target Target, op esdsl.Operator, values []string) esdsl.Condition {
	conditions := []esdsl.Condition{}
	for _, key := range slices.Sorted(maps.Keys(target.Where)) {
		conditions = append(conditions, esdsl.Condition{Op: esdsl.OpTerm, Field: key, Value: esdsl.Literal(target.Where[key])})
	}
	if op != esdsl.OpExists {
		conditions = append(conditions, valueCondition(op, target.Field, values))
	}
	return esdsl.Condition{Op: esdsl.OpNested, Path: target.Nested, Conditions: conditions}
}

// IgnoringCase is condition with every terms clause in it matching text in any
// case. A boolean or integer field has no case, and OpenSearch refuses to
// ignore it.
func (d Definition) IgnoringCase(condition esdsl.Condition) esdsl.Condition {
	condition.Conditions = slices.Clone(condition.Conditions)
	for i := range condition.Conditions {
		condition.Conditions[i] = d.IgnoringCase(condition.Conditions[i])
	}
	if field, mapped := d.fieldBySource(condition.Field); condition.Op != esdsl.OpTerms || mapped && (field.Type == "boolean" || slices.Contains(integerTypes, field.Type)) {
		return condition
	}
	ignore, terms := true, []esdsl.Condition{}
	for i := range condition.Values {
		terms = append(terms, esdsl.Condition{Op: esdsl.OpTerm, Field: condition.Field, Value: &condition.Values[i], CaseInsensitive: &ignore})
	}
	either := anyOf(terms)
	either.Occur = condition.Occur
	return either
}

func (d Definition) fieldBySource(name string) (Field, bool) {
	for _, field := range d.Fields {
		if field.Source == name || field.Query == name {
			return field, true
		}
	}
	return Field{}, false
}

func valueCondition(op esdsl.Operator, field string, values []string) esdsl.Condition {
	switch op {
	case esdsl.OpExists:
		return esdsl.Condition{Op: op, Field: field}
	case esdsl.OpTerms:
		literals := make([]esdsl.Value, len(values))
		for i, value := range values {
			literals[i] = *esdsl.Literal(value)
		}
		return esdsl.Condition{Op: op, Field: field, Values: literals}
	default:
		return esdsl.Condition{Op: op, Field: field, Value: esdsl.Literal(values[0])}
	}
}
