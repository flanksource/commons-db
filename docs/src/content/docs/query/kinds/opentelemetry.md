---
title: opentelemetry
description: The opentelemetry kind — OpenTelemetry or Jaeger span documents stored in OpenSearch, normalized to one canonical span row and groupable into traces.
sidebar:
  label: opentelemetry
  order: 17
---

The `opentelemetry` kind reads span documents from an OpenSearch index and normalizes each one into a canonical span row. It sends the same search body as [`opensearch`](/query/kinds/opensearch/), so it shares that kind's filters, sort, paging and cursors. What it adds is span awareness: the document formats, the field names a span is normalized from, and the trace views of [`render: traces`](/query/traces/).

## Connection

An [`opentelemetry`](/connections/types/opentelemetry/) connection that names a nested [`opensearch`](/connections/types/opensearch/) connection holding the spans, or an `opensearch` or `elasticsearch` connection itself. A connection is required, and a missing one fails with `opentelemetry connection is required`.

An option is resolved from the request's `provider.options` first, then from the `opentelemetry` connection's properties, then from the nested OpenSearch connection's. The properties are `index`, `format`, `span_layout`, `paging_mode` and `paging_threshold`, and the paging properties are read from the nested connection. A connection whose `format` is not `flat` or `jaeger` fails with an error that names the connection.

## Spec fields

| Field | YAML key | Meaning |
| --- | --- | --- |
| Format | `options.format` | `flat` (default) or `jaeger`. The layout of the documents |
| Index | `options.index` | The index or pattern. Defaults to `otel-traces-*` |
| Date field | `options.dateField` | The date field the time window and the default sort use. Defaults to `@timestamp` |
| Trace id field | `options.traceIdField` | The document field a span's trace id is read from, ahead of the names normalization tries itself |
| Span id field | `options.spanIdField` | The same, for the span id |
| Parent id field | `options.parentIdField` | The same, for the parent span id |
| Parent ref type | `options.parentRefType` | Which Jaeger reference type names the parent |
| Service field | `options.serviceField` | The same, for the service name |
| Operation field | `options.operationField` | The same, for the operation name |
| Status fields | `options.statusFields` | The fields a span's status is read from |
| Unwrap | `options.unwrap` | Rules applied before normalization. Each is a `field` (a top-level key or a dotted path) and `as`: `key_values` turns a list of `{key, value}` entries into an object, and `json` decodes JSON text into its value |
| Select fields | `options.selectFields` | Requests these fields on each hit |
| Source excludes | `options.sourceExcludes` | Excludes these fields from `_source` |
| Limit | `options.limit` | The most hits to return. A string or a number |
| Search | `options.search` | A structured search. The trace options above fill whatever it leaves unset |
| Paging mode, threshold | `options.pagingMode`, `options.pagingThreshold` | As for [`opensearch`](/query/kinds/opensearch/#paging). They inherit from the nested connection |
| Query | `search` (profile level), or `query` | The structured search, or a raw body, as for `opensearch` |

The old `provider.options.params` is no longer accepted. A profile that still carries it fails with a message to re-import it as `provider.options.search`, because decoding is lenient and the profile would otherwise silently lose every filter it declares. A profile's canonical `spans` mappings are a helper layered on top of the field options, not a replacement for them.

## Capabilities

| Capability | Support |
| --- | --- |
| Column filters | Yes. Row paths are translated to document fields, including nested tag lists |
| Filter value lookup | Yes |
| Requested sort | Yes |
| Paging | Offset and cursor, as for `opensearch` |
| Array filters | Yes |
| Live tail | No |

A profile with no `order` is paged by its search's sort, or by `dateField` newest first, with `_id` as the tiebreaker.

## Example

```yaml
profile: Service traces
render: traces
provider:
  type: opentelemetry
  connection: connection://search
  options:
    index: otel-traces-*
```

A Jaeger index whose spans keep tags as `key` and `value` lists:

```yaml
profile: Jaeger spans
render: traces
provider:
  type: opentelemetry
  connection: connection://jaeger-search
  options:
    format: jaeger
    index: jaeger-span-*
    dateField: startTimeMillis
    unwrap:
      - {field: tags, as: key_values}
      - {field: process.tags, as: key_values}
```

## Rows

Without `render: traces`, each hit is normalized into the canonical span fields: `trace_id`, `span_id`, `parent_id`, `timestamp` (RFC 3339), `duration_ms`, `service`, `operation`, `status` and `kind`, plus `id`, `service_name` and `operation_name`. The span's attributes become columns unless a document field already has that name, and the full normalized span is kept under `_trace`. The original document keys stay on the row, so a column can read either.

Normalization recognizes the canonical names, Jaeger ids, references and microsecond durations, and OTLP timestamps and explicit duration units. A span without a duration or an end time, a negative duration, or an ambiguous document fails with an error that names its index and id, instead of being dropped.

With `render: traces`, rows are the raw documents and the trace views read the normalized spans from hidden metadata. See [trace profiles](/query/traces/) for `spans` mappings, span layouts, canonical conditions and the trace HTTP API.

## Limits and gotchas

- The default index is `otel-traces-*` with `@timestamp`. A Jaeger index names its date field `startTimeMillis`. When that field is mapped as a number and not a date, the kind fills in `epoch_millis` for you. Any other numeric time field needs `search.timeFieldFormat`.
- Only the loaded rows are grouped into traces, so a trace can be incomplete when a limit cuts it.
- Ranges on nested Jaeger attributes fail, because the values are indexed as keyword strings. See [trace profiles](/query/traces/).
- There is no tail. To follow spans live, use [`opensearch`](/query/kinds/opensearch/) with `trace:`.
