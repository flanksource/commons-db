package schema

// sourceSection is the x-clicky-section a provider option carries when it
// describes the source a profile reads — the shape of its documents — rather
// than the query it runs, so the profile editor shows it in the Source panel.
const sourceSection = "source"

func addOpenTelemetryOptions(props Schema) {
	addOpenSearchPagingOptions(props)
	props["index"] = strProp("Index", "Index or index pattern")
	// x-clicky-field-names: a host that has inspected the index offers its
	// field names; wildcards (such as process.*) can still be typed.
	props["selectFields"] = fieldNamesProp("Select fields", "Fields read from each span document; empty reads the whole document")
	props["sourceExcludes"] = fieldNamesProp("Source excludes", "Fields left out of each span document, such as large payloads")
	props["search"] = searchSpecProp()

	props["format"] = Schema{
		"type": "string", "title": "Document format", "enum": []string{"flat", "jaeger"},
		"description": "How span documents are shaped. Flat: one OpenTelemetry span per document with dotted fields " +
			"(trace_id, span_id, @timestamp, attributes.*). Jaeger: Jaeger's span documents (traceID, spanID, " +
			"startTime in microseconds, tags and process.tags as key/value lists). Empty detects it per document.",
		"x-enum-display": "segmented",
		"x-enum-labels":  map[string]string{"flat": "Flat", "jaeger": "Jaeger"},
	}
	props["dateField"] = fieldNameProp("Date field", "Field holding the span start time")
	// Where a span's identity and shape are read from, ahead of the names
	// normalization tries; the profile's `spans` mappings layer on top.
	for field, text := range map[string][2]string{
		"traceIdField":   {"Trace ID field", "Field holding the trace id"},
		"spanIdField":    {"Span ID field", "Field holding the span id"},
		"parentIdField":  {"Parent ID field", "Field holding the parent span id"},
		"parentRefType":  {"Parent reference type", "Reference type naming the parent in a Jaeger `references` list (default CHILD_OF)"},
		"serviceField":   {"Service field", "Field holding the service name"},
		"operationField": {"Operation field", "Field holding the operation name"},
	} {
		if field == "parentRefType" {
			props[field] = strProp(text[0], text[1])
		} else {
			props[field] = fieldNameProp(text[0], text[1])
		}
	}
	props["statusFields"] = fieldNamesProp("Status fields", "Fields read, in order, for the span status before the standard ones")
	props["unwrap"] = unwrapProp()
	for order, field := range []string{"format", "dateField", "traceIdField", "spanIdField", "parentIdField", "parentRefType", "serviceField", "operationField", "statusFields", "unwrap"} {
		props[field].(Schema)["x-clicky-section"] = sourceSection
		props[field].(Schema)["x-clicky-order"] = 10 + order
	}
}

// fieldNameProp is a single document field name: a host that has inspected the
// connection's index offers its mapped fields, and a typed path still commits.
func fieldNameProp(title, description string) Schema {
	s := strProp(title, description)
	s["x-clicky-field-names"] = true
	return s
}

func unwrapProp() Schema {
	return Schema{
		"type": "array", "title": "Unwrap fields", "x-clicky-preview": "unwrap",
		"description": "Document fields rewritten before spans are read: a key/value list (such as Jaeger tags) " +
			"becomes an object keyed by key, and JSON text becomes the value it encodes.",
		"items": Schema{
			"type": "object", "required": []string{"field", "as"},
			"properties": Schema{
				"field": Schema{
					"type": "string", "title": "Field", "description": "Top-level key, or a dotted path into nested objects", "x-clicky-order": 1,
					// A host that has sampled the documents offers their field paths.
					"x-clicky-field-names": true,
				},
				"as": Schema{
					"type": "string", "title": "As", "enum": []string{"key_values", "json"}, "x-clicky-order": 2,
					"x-enum-display": "segmented",
					"x-enum-labels":  map[string]string{"key_values": "Key/values", "json": "JSON"},
				},
			},
		},
	}
}
