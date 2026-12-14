---
title: jaeger
description: The jaeger kind — the Jaeger HTTP query API, searching traces by service or fetching one trace by id, with one row per span.
sidebar:
  label: jaeger
  order: 18
---

The `jaeger` kind queries the Jaeger HTTP query API and returns one row per span. With a trace id as the `query` it fetches that trace. Otherwise it searches traces for a service. To read Jaeger spans that are stored in OpenSearch instead, use [`opentelemetry`](/query/kinds/opentelemetry/) with `format: jaeger`.

## Connection

A `jaeger` connection, which is an [`http`](/connections/types/http/) connection to the Jaeger query service, referenced as `provider.connection: connection://name`, whose URL is the Jaeger query base URL. With no connection URL, `options.url` is an inline base URL. A request with neither fails with `jaeger query base url is required`. The client's HTTP traffic is captured under the `jaeger` feature.

## Spec fields

| Field | YAML key | Meaning |
| --- | --- | --- |
| URL | `options.url` | Inline base URL. Takes precedence over the connection's URL |
| Service | `options.service` | Required for a search. The service whose traces are returned |
| Operation | `options.operation` | Narrows the search to one operation |
| Lookback | `options.lookback` | How far back to search, such as `1h` |
| Start | `options.start` | The start of the search window |
| End | `options.end` | The end of the search window |
| Limit | `options.limit` | The most traces to return, as a string |
| Min duration | `options.minDuration` | Only traces at least this long |
| Max duration | `options.maxDuration` | Only traces at most this long |
| Tags | `options.tags` | A tag filter in Jaeger's own syntax |
| Query | `query` | A trace id. When set, the kind fetches `GET /api/traces/{id}` and ignores the search options |

With no `query`, the kind searches `GET /api/traces` with the non-empty options as query parameters. A search without `options.service` fails with `jaeger search requires options.service (or set the profile query to a trace id)`.

## Capabilities

| Capability | Support |
| --- | --- |
| Column filters | No native filters. The search options narrow the read at the Jaeger query service |
| Requested sort | No |
| Paging | Offset over the buffered result |
| Live tail | No |

## Example

The spans of a service as a logs view, with CEL columns mapping them onto the canonical log columns:

```yaml
profile: Jaeger Traces
render: logs
provider:
  type: jaeger
  connection: connection://jaeger
  options:
    service: policy-api
    lookback: 1h
    limit: "200"
columns:
  - name: timestamp
    label: Time
    type: datetime
    cel: row.startTime
  - name: level
    label: Level
    type: status
    cel: "'error' in row.tags ? 'error' : 'info'"
  - name: logger
    label: Service
    cel: row.serviceName
  - name: message
    label: Operation
    cel: row.operationName
  - name: duration
    label: Duration
    type: duration
    cel: row.duration
```

## Rows

One row per span, from every trace the response holds:

| Column | Meaning |
| --- | --- |
| `traceID`, `spanID` | The span's identity |
| `operationName` | The operation |
| `serviceName` | The service, from the span's process |
| `startTime` | The start, as a UTC time converted from Jaeger's epoch microseconds |
| `duration` | The duration, as a duration converted from microseconds |
| `tags` | A map that merges the span's process (resource) tags with the span's own tags. On a key collision the span's tag wins |

A CEL column can read a tag with `row.tags['k8s.pod.name']`. Test for presence with `'error' in row.tags`, since a missing key is an error.

## Limits and gotchas

- The read is buffered, so each page request calls the Jaeger query API again.
- A search returns whole traces up to `limit`, so the number of rows is the number of spans in them, not the limit.
- Per-span filtering stays at the Jaeger query service, through `tags`, `operation` and the duration bounds.
- The response body is capped at 25 MiB by default. The error names the `query.http.body.max_size_bytes` property, which raises the cap.
