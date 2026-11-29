package providers

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/flanksource/commons-db/otel/span"
	"github.com/flanksource/commons-db/query"
)

var _ query.FilterTargetTranslator = openTelemetryProvider{}

// TranslateFilterTarget reverses the pre-processing openTelemetryRow applies
// between the search response and the row a column reads, in the order that
// decides a row key: span normalization overwrites document keys, the unwrap
// rules reshape the document beneath it, and a normalized attribute is copied to
// the top of the row only where no document key already sits.
//
// A target that already picks an entry of a container came from a JSONPath over
// the raw list, so there is nothing to reverse.
func (openTelemetryProvider) TranslateFilterTarget(config query.ProviderConfig, target query.JSONPathFilterTarget) (query.TranslatedFilterTarget, error) {
	options, err := query.DecodeOptions[OpenTelemetryOptions](config.Options)
	if err != nil {
		return query.TranslatedFilterTarget{}, err
	}
	if err := options.Validate(); err != nil {
		return query.TranslatedFilterTarget{}, err
	}
	options.withDefaults()
	if target.Container != "" {
		return query.TranslatedFilterTarget{Target: target}, nil
	}
	return options.rowPathTarget(target.Field), nil
}

// rowPathTarget is the document selection a span row path was read from.
func (options OpenTelemetryOptions) rowPathTarget(field string) query.TranslatedFilterTarget {
	root, rest, _ := strings.Cut(field, ".")
	if translated, ok := spanRowTarget(options, root, rest); ok {
		return translated
	}
	if translated, ok := unwrapRowTarget(options.Unwrap, field); ok {
		return translated
	}
	if options.Format == "jaeger" && !jaegerDocumentRoots[root] {
		return keyValueEntry("tags", field)
	}
	return fieldTarget(field)
}

// assertDeclaredSpanFormat refuses a request whose column filters, lookups or
// order were resolved under a span format other than the one it runs with.
//
// Bindings are resolved from the profile alone — they describe the profile to
// the OpenAPI surface and the browser, with no connection in reach — so the
// format they assume is the one provider.options declares. A connection that
// supplies the format itself is only known here, and a field the two formats
// read from different places was resolved against the wrong one. The search's
// own conditions are translated with the effective options, so only the
// statically resolved fields are checked.
func assertDeclaredSpanFormat(req query.ProviderRequest, options OpenTelemetryOptions) error {
	declared, _ := req.Options["format"].(string)
	if declared == options.Format {
		return nil
	}
	assumed := options
	assumed.Format = declared
	fields := make([]string, 0, len(req.Filters)+len(req.Order))
	for _, filter := range req.Filters {
		if filter.Nested == "" {
			fields = append(fields, filter.Field)
		}
	}
	for _, by := range req.Order {
		if by.Nested == "" {
			fields = append(fields, by.Column)
		}
	}
	for _, field := range fields {
		if !reflect.DeepEqual(assumed.rowPathTarget(field), options.rowPathTarget(field)) {
			return fmt.Errorf(
				"%q was resolved without a span format, but the connection sets format %q, which reads it from elsewhere; declare provider.options.format: %s",
				field, options.Format, options.Format)
		}
	}
	return nil
}

// jaegerDocumentRoots are the top-level keys of a span document Jaeger writes,
// and the hit metadata openSearchRows adds beside them. Any other top-level row
// key on a Jaeger index is a span attribute openTelemetryRow promoted from tags.
var jaegerDocumentRoots = map[string]bool{
	"traceID": true, "spanID": true, "parentSpanID": true, "flags": true, "operationName": true,
	"references": true, "startTime": true, "startTimeMillis": true, "duration": true,
	"tags": true, "tag": true, "logs": true, "process": true,
	"_id": true, "_index": true, "source_id": true, "source_index": true,
}

// unwrapRowTarget maps a path under an unwrap rule's field. A key/value list
// becomes an object keyed by each entry's key, so a path below it names one
// entry: the key is everything after the rule's field, dots and all, and the
// value is that entry's value. Key and value must be matched on the same entry,
// so the selection is nested inside the list; an index that maps the list as a
// plain object array refuses the nested clause, which is the loud failure
// wanted, because a flat pair of clauses would match a document carrying the key
// on one entry and the value on another.
//
// JSON text decoded in the row has no field in the index to compare against.
func unwrapRowTarget(rules []span.UnwrapRule, field string) (query.TranslatedFilterTarget, bool) {
	var matched *span.UnwrapRule
	for index, rule := range rules {
		if field != rule.Field && !strings.HasPrefix(field, rule.Field+".") {
			continue
		}
		if rule.As == span.UnwrapJSON {
			return unfilterable(fmt.Sprintf("its value is unwrapped from JSON text in %q, which the index stores as text", rule.Field)), true
		}
		if matched == nil || len(rule.Field) > len(matched.Field) {
			matched = &rules[index]
		}
	}
	switch {
	case matched == nil:
		return query.TranslatedFilterTarget{}, false
	case matched.Field == field:
		return unfilterable(fmt.Sprintf("it is the whole key/value list %q, not one entry of it", field)), true
	default:
		return keyValueEntry(matched.Field, strings.TrimPrefix(field, matched.Field+".")), true
	}
}

// spanRowTarget maps the keys span normalization writes over the document, and
// on a Jaeger index the canonical attributes./resource. names a search is
// written in. ok is false for any other root.
//
// Where those keys come from depends on the span format, which normalization
// otherwise sniffs per document. A profile that does not declare it gets no
// guess: the name offers no filter, and an explicit one is refused.
func spanRowTarget(options OpenTelemetryOptions, root, rest string) (query.TranslatedFilterTarget, bool) {
	switch root {
	case "_trace":
		return unfilterable("_trace is the normalized span, built after the read"), true
	case "source_id":
		return fieldTarget("_id"), rest == ""
	case "source_index":
		return fieldTarget("_index"), rest == ""
	}
	attributes := root == "_span_attributes" || root == "_resource"
	if options.Format == "jaeger" && (root == "attributes" || root == "resource") {
		attributes, root = true, map[string]string{"attributes": "_span_attributes", "resource": "_resource"}[root]
	}
	_, canonical := jaegerSpanFields[root]
	if (attributes || canonical) && options.Format == "" {
		return unfilterable(fmt.Sprintf("where %q is read from depends on the span format; declare provider.options.format: jaeger or flat", root)), true
	}
	if attributes {
		if rest == "" {
			return unfilterable(fmt.Sprintf("%q is the whole normalized attribute map", root)), true
		}
		return spanAttributeTarget(options, root, rest), true
	}
	fields := flatSpanFields(options)
	if options.Format == "jaeger" {
		fields = jaegerSpanFields
	}
	translated, ok := fields[root]
	if !ok {
		return query.TranslatedFilterTarget{}, false
	}
	if rest != "" {
		return unfilterable(fmt.Sprintf("%q is a scalar span field with nothing beneath it", root)), true
	}
	return translated, true
}

// spanAttributeTarget maps one key of the normalized attribute or resource map.
// On a Jaeger index each comes from one nested key/value list. Elsewhere the map
// is merged from several shapes at once (attributes, tags, tag.* and
// _attributes), so no single field holds a key.
func spanAttributeTarget(options OpenTelemetryOptions, root, key string) query.TranslatedFilterTarget {
	if options.Format != "jaeger" {
		return unfilterable(fmt.Sprintf("%s is merged from several document fields, so no one field holds %q", root, key))
	}
	if root == "_span_attributes" {
		return keyValueEntry("tags", key)
	}
	if key == "service.name" {
		return fieldTarget("process.serviceName")
	}
	return keyValueEntry("process.tags", key)
}

// jaegerSpanFields is where Jaeger's own schema keeps each normalized span key.
// Its schema is fixed, so the configured field options — which normalization
// only tries ahead of its own names — cannot name a field Jaeger does not write.
var jaegerSpanFields = map[string]query.TranslatedFilterTarget{
	"trace_id": fieldTarget("traceID"), "span_id": fieldTarget("spanID"), "id": fieldTarget("spanID"),
	"service": fieldTarget("process.serviceName"), "service_name": fieldTarget("process.serviceName"),
	"operation": fieldTarget("operationName"), "operation_name": fieldTarget("operationName"),
	"timestamp": fieldTarget("startTimeMillis"),
	"kind":      keyValueEntry("tags", "span.kind"),
	"parent_id": unfilterable("Jaeger records the parent as the CHILD_OF entry of references"),
	"duration_ms": unfilterable(
		"Jaeger stores duration in microseconds; filter the duration column instead"),
	"status": unfilterable("the status is normalized from the error and otel.status_code tags"),
}

// flatSpanFields is where a flat span document keeps each normalized span key:
// the configured field when the profile names one, the conventional name
// otherwise.
func flatSpanFields(options OpenTelemetryOptions) map[string]query.TranslatedFilterTarget {
	configured := func(field, fallback string) query.TranslatedFilterTarget {
		if field != "" {
			return fieldTarget(field)
		}
		return fieldTarget(fallback)
	}
	return map[string]query.TranslatedFilterTarget{
		"trace_id": configured(options.TraceIDField, "trace_id"),
		"span_id":  configured(options.SpanIDField, "span_id"), "id": configured(options.SpanIDField, "span_id"),
		"parent_id": configured(options.ParentIDField, "parent_id"),
		"service":   configured(options.ServiceField, "service_name"), "service_name": configured(options.ServiceField, "service_name"),
		"operation": configured(options.OperationField, "operation_name"), "operation_name": configured(options.OperationField, "operation_name"),
		"timestamp": fieldTarget(options.DateField),
	}
}

func keyValueEntry(container, key string) query.TranslatedFilterTarget {
	return query.TranslatedFilterTarget{
		Target: query.JSONPathFilterTarget{
			Field: container + ".value", Container: container,
			Where: map[string]string{container + ".key": key},
		},
		Nested: container,
	}
}

func fieldTarget(field string) query.TranslatedFilterTarget {
	return query.TranslatedFilterTarget{Target: query.JSONPathFilterTarget{Field: field}}
}

func unfilterable(reason string) query.TranslatedFilterTarget {
	return query.TranslatedFilterTarget{Unfilterable: reason}
}
