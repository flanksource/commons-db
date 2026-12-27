---
title: Trace profiles
description: render traces, span mappings, canonical span conditions, span layouts and the trace HTTP API for OpenSearch and OpenTelemetry indexes.
sidebar:
  label: Trace profiles
  order: 6
---

A profile with `render: traces` reads span documents from an [`opensearch`](/query/kinds/opensearch/) or [`opentelemetry`](/query/kinds/opentelemetry/) index and groups them into traces, so a frontend can draw each trace's waterfall and inspect its spans. The explorer exposes a Traces tab on OpenSearch, Elasticsearch and OpenTelemetry connections, and OpenTelemetry connections open it by default. Under Filters you select the index pattern and the flat or Jaeger format. The defaults are `otel-traces-*`, flat documents, the last hour and 100 traces.

`render: traces` is separate from `render: trace`, which identifies a live streaming session. See [streaming and sessions](/query/streaming/).

```yaml
profile: Service traces
render: traces
provider:
  type: opentelemetry
  connection: connection://search
  options:
    index: otel-traces-*
```

## Searching traces

Discovered index groups use wildcard targets such as `jaeger-span-*` in the connection browser and in generated profiles. OpenSearch resolves matching indexes when a search starts, including rotations added after catalog discovery. Group counts describe discovered indexes, and selecting one index queries only that index.

Trace searches and trace exports always read by sort keys. The end of the time range is fixed when the search starts, and each next page leaves out the traces already listed.

A trace is found by one span that meets every filter, as in Jaeger. Filters met only on different spans of a trace do not find it, unless they are given in `and`.

- Services, operations, statuses, attributes, span durations and their exclusions are all conditions on the same span. Excluding a service therefore asks for a matching span outside that service, and does not drop every trace that contains it.
- Includes are any-of within a service, operation or status filter and per attribute key, and all-of across keys.
- `db.system`, `db.system=postgresql` and `http.route=/orders/*` match presence, equality and a wildcard.
- `and` is a JSON array of up to three more span filters, each met by any span of the trace, the same one or another.
- Only `minSpans` applies to the complete trace.

Filter values are looked up on demand. `?__lookup=filters&__lookup_filter=services` (or `operations`, `attributes`, `attribute:<key>`) returns the values found on spans that match the rest of the filter, `__lookup_q` searches them, and `__group` names the `and` filter they are for.

Open a result or a scatter point to inspect its waterfall. Selecting a span updates the URL. Consecutive database calls group by default, and you can expand the group or use the arrow keys to inspect individual calls. A span whose parent is missing stays visible as part of a partial trace.

### HTTP API

Both endpoints are `GET` requests, scoped to the connection named in the path:

```sh
curl 'http://localhost:8080/api/v1/connection/search/browser/traces?index=otel-traces-*&lookback=1h&minSpans=2'
curl 'http://localhost:8080/api/v1/connection/search/browser/traces/0123456789abcdef0123456789abcdef?index=otel-traces-*'
```

For Jaeger indexes, add `format=jaeger&index=jaeger-span-*`. Request `Accept: application/schema+json` on the search endpoint for the query schema. The server's OpenAPI document includes both result schemas. Limits are applied after grouping; a search never fails for the size of its window. OpenSearch names the traces of the page, newest matching span first, and up to 20,000 of their spans are read. When they hold more, the search returns the first traces that fit and reports `truncated`. `truncated` is also set when a search stops before it has checked every candidate, and `totalIsMinimum` when `total` is a lower bound. A search that takes longer than 30 seconds answers `504`. A search whose index matches nothing on the cluster answers `404` with code `trace_index_not_found` and the pattern it searched in `context.index`.

Telltale uses the same views and query implementation at `/otel` and `/otel/:traceId`, retaining its Received and Recorded sources alongside configured OpenSearch connections.

## Span normalization and mappings

The server normalizes source spans before aliases and column mapping. It recognizes canonical fields, Jaeger ids, references and microsecond durations, and OTLP timestamps and explicit duration units. An invalid or ambiguous span returns an error. Aliases and CEL columns can then read canonical fields such as `span_id`, `timestamp` and `duration_ms`.

The `spans` block maps source values into the canonical model the waterfall and inspector use. Omit a target for automatic detection, or configure `source`, `cel` or `jsonpath` (with an optional source root). Numeric timing sources accept `unit: s`, `ms`, `us` or `ns`:

```yaml
spans:
  service:
    source: process.serviceName
  durationMs:
    source: duration
    unit: us
```

Canonical mappings live under `spans`, and superseded provider field mappings are removed.

### Listing columns

Listing columns are selected from the canonical fields and the normalized span and resource attributes. **Reset to default** restores `timestamp`, `service`, `operation`, `duration` and `status`, with hidden `trace_id`, `span_id` and `parent_id`, and does not need a sample. Sampling does not append provider fields. Attribute columns use literal-key JSONPaths into `_span_attributes` or `_resource`, which preserves names such as `http.method`.

A column that no sampled row has a value for never blocks saving. The preview warns about it, and the warning says whether the column has no source yet or whether its source is empty in every sampled row. Changes remain drafts until you save the profile.

The listing uses the profile's configured columns, labels and formats. Canonical spans travel separately in hidden `_trace` metadata, so hiding or renaming a display column never loses waterfall or inspector detail. Profile filters and paging remain available, but traces can be incomplete because only the loaded rows are grouped.

### Previewing a mapping

The editor previews the listing and details from retained sample input. Every `POST /api/v1/profile/sample` response carries a `sampleId`, and the server keeps that sample's mapping input rows. A mapping edit calls `POST /api/v1/profile/sample/mapping` with `{ "profile": <draft>, "sampleId": <sampleId> }`, so each edit sends only the draft however large the sampled documents are. To map rows that came from somewhere other than a sample, such as one value previewed as each data type, send `rows` instead of `sampleId`. The call applies normalization, aliases and columns without querying the provider. The response includes:

- the pre-alias `normalizedRows`
- the normalized `availableColumns` catalogue
- the mapped `rows`
- the `resultColumns`
- the formatted clicky `document`
- the `unresolvedColumns`, each with a `reason` of `no_source` or `no_value`

A sample stays retained for 30 minutes after its last preview, within a shared 256 MiB budget. After that the mapping call answers `410` with code `sample_expired`, and the editor samples again. Sample endpoint errors are JSON with a `code`, and a body over the 2 MiB request limit answers `413` with code `payload_too_large` and `context.limitBytes`. Run a new sample after changing the source query or processors. Direct canonical source mappings also resolve backend filter fields, and computed mappings require an explicit backend filter field.

For local sibling-source verification, run `make -C cmd/query build UI_BUILD_MODE=development PNPM='corepack pnpm@11.22.0'`, then `.bin/query serve -p 8086 --dev`. Production builds use the published clicky-ui package.

## Traces of a profile

`GET /api/v1/profile/{name}/traces` and `/traces/{traceId}` search and open the traces of an `opentelemetry` profile, with the same query parameters except `index` and `format`, which the profile owns. The profile's top-level `search` and its params bound every read, filter value lookups included. A host scopes an application's traces by naming a profile with a hidden param, which a caller can narrow but not replace:

```yaml
profile: traces.environment
render: traces
provider:
  type: opentelemetry
params:
  - name: environment_services
    type: list
    field: service
    hidden: true
    required: true
    default: "{{ environment.services }}"
```

A trace with no span the profile admits is not found, and opening it by ID answers `404`. One that has such a span is read whole, including spans of other services. A profile that filters in `query` or `provider.options.search` is refused, because a trace search would not apply those filters.

## Portable span conditions

In **Source & Query**, choose **Use canonical conditions** to import the current native query. The editor keeps logical conditions in the profile's top-level `search` and previews the OpenSearch query resolved for the selected connection. Conversion only changes the draft. Changing a connection re-inspects its index mappings and preserves the logical conditions and parameter references.

```yaml
profile: Slow checkout spans
render: traces
provider:
  type: opensearch
  connection: connection://traces
search:
  size: 100
  query:
    op: bool
    conditions:
      - op: term
        field: service
        value: checkout
      - op: range
        field: duration_ms
        gte: 250
```

Set `properties.index` on each connection, for example `jaeger-span-*` or `otel-traces-*`, to reuse a profile without a connection-specific index in it. `provider.options.index` is an explicit profile override. OpenTelemetry connections can inherit the index and layout from their nested OpenSearch connection.

The canonical query fields are:

| Field | Meaning |
| --- | --- |
| `trace_id`, `span_id`, `parent_id` | Span identity |
| `timestamp` | RFC 3339 |
| `duration_ms` | Milliseconds |
| `service`, `operation`, `status`, `kind` | Span attributes |
| `attributes.<key>` | A span attribute. The suffix is a literal attribute key, for example `attributes.http.method` |
| `resource.<key>` | A resource attribute, for example `resource.service.name` |

Mapped Jaeger, canonical and flat OTLP fields resolve automatically, including keyword multifields, known timestamp and duration units, and status encodings. Queries, sorts, listing filters and returned spans use the same resolved layout, and normalization runs before aliases and column mapping.

### Jaeger nested tags

A Jaeger index that keeps attributes in the nested `tags` and `process.tags` key and value lists, without tags-as-fields, resolves `attributes.<key>` and `resource.<key>` through nested queries. Term, terms, match, prefix, wildcard and exists filters, listing include and exclude, column sorts and facet lookups all pin the entry by its key and read its `value`. Facet counts are spans, not tag entries. A scalar mapping such as Jaeger's `tag.db@operation` wins over the nested list when both exist.

Ranges on nested attributes return an error, because the values are indexed as keyword strings and would compare lexically. For typed numeric ranges, enable Jaeger `--es.tags-as-fields.all` (or an allowlist) or flatten the tags with an ingest pipeline. Both apply only to newly written indices.

### Span layouts

For custom source names or units, set `properties.span_layout` on the connection to a JSON string:

```json
{"fields":{"trace_id":{"source":"ids.trace"},"span_id":{"source":"ids.span"},"timestamp":{"source":"clock","unit":"ns"},"duration_ms":{"source":"elapsed","unit":"us"},"service":{"source":"workload"}}}
```

Each entry's `source` identifies the document path. An optional `query` selects an exact-match keyword multifield, `unit` specifies numeric time units (`s`, `ms`, `us`, `ns`), and `values` maps canonical enum values to native values. Live mappings validate these paths. Keep connection-specific layouts on connections so the same logical profile can move between them.

Other key and value attribute lists can be declared in the same JSON with `nested` rules, for example `{"nested":[{"prefix":"attributes.","path":"labels","key":"labels.name","value":"labels.value"}]}`. The prefix must be `attributes.` or `resource.`, and the key and value must be keyword leaves of the nested `path`.

Computed CEL and JSONPath span mappings and aggregate attribute or resource mappings cannot be inverted into source conditions, and they return an error for portable searches. Configure their individual fields on the connection instead.

### Importing and converting a query

`POST /api/v1/profile/sample/query` accepts:

```json
{ "profile": {}, "direction": "source", "query": {}, "params": {} }
```

`direction` is `source` or `canonical`, `query` is an optional raw DSL, and `params` holds parameter values. It inspects metadata without searching documents and returns the canonical structured `search`, the canonical and native DSL, and the resolved layout. The endpoint imports supported boolean, term, range, existence and text conditions. Missing or ambiguous fields, nested queries, embedded query-string field references, unsupported source projections or aggregations, and non-invertible source-specific parameter values produce explicit errors. A top-level `search` is mutually exclusive with a raw `query` and with a native `provider.options.search`.
