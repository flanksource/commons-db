---
title: loki
description: The loki kind — LogQL range queries against Loki returning one row per log line, with a websocket live tail.
sidebar:
  label: loki
  order: 10
---

The `loki` kind runs a LogQL range query against Loki and returns one row per log line. It can also tail the same query live over Loki's websocket endpoint when a profile is followed or declares `trace:`.

## Connection

A [`loki`](/connections/types/loki/) connection, referenced as `provider.connection: connection://name`. With no connection, `options.url` is an inline Loki base URL. HAR capture is maintained by the underlying searcher under the `loki` feature.

## Spec fields

| Field | YAML key | Meaning |
| --- | --- | --- |
| URL | `options.url` | Inline base URL used when no connection is referenced |
| Start | `options.start` | The start of the range |
| End | `options.end` | The end of the range |
| Since | `options.since` | How far back to read, such as `1h` |
| Limit | `options.limit` | The most lines to return, as a string such as `"500"` |
| Step | `options.step` | The query step, for a metric LogQL query |
| Direction | `options.direction` | `forward` or `backward`, the order Loki returns lines in |
| Query | `query` | The LogQL query, including the stream selector |

## Capabilities

| Capability | Support |
| --- | --- |
| Column filters | No native filters. Template parameters into the LogQL selector |
| Requested sort | No |
| Paging | Offset over the buffered result |
| Live tail | Yes, over Loki's websocket endpoint |

A tail keeps only `query`, `start` and `limit`. An end, a step and a direction describe a window nobody is asking for in a tail, so they do not carry over. A `limit` that is not a number fails, instead of becoming Loki's own default backfill.

## Example

```yaml
profile: Kubernetes Logs
render: logs
provider:
  type: loki
  connection: connection://loki
  options:
    limit: "500"
    since: 1h
query: '{namespace="{{.params.namespace}}", pod=~"{{.params.pod}}.*"}'
params:
  - name: namespace
    label: Namespace
    type: string
    required: true
  - name: pod
    label: Pod prefix
    type: string
    default: ""
columns:
  - name: timestamp
    label: Time
    type: datetime
  - name: level
    label: Level
    type: status
    cel: 'has(row.severity) ? row.severity : "info"'
  - name: pod
    label: Pod
    cel: 'has(row.pod) ? row.pod : ""'
  - name: message
    label: Message
```

## Rows

Each row has `timestamp` and `message`. The other columns appear when the line has them:

| Column | Meaning |
| --- | --- |
| `id` | The line's id within its result, which an order ending in it can page by |
| `hash` | The message with its variable parts tokenized out, which lets `cel.dedupe` see two spellings of one error as one |
| `count`, `lastObserved` | Set on a line that was already folded |
| `severity`, `host`, `source` | From the line, when present |
| The stream's labels | Each Loki label as a column, unless it would replace one of the columns above |

Combine the kind with `logs.json`, `logs.logfmt`, `logs.dedupe` or `java.stacktrace` to turn raw bodies into structured, folded rows. See [processors](/query/processors/).

## Limits and gotchas

- The read is buffered, so each page request runs the LogQL query again. Bound it with `limit` and `since`.
- Without a declared `order`, Loki's rows are in the direction Loki returned them. The kind applies no requested sort.
- Filter in the LogQL. A parameter that declares `field` is refused on this kind, because it does not compile server-side column filters and an excluded value would be dropped.
- A tail's websocket read is not bound to the request context, so a stopped tail can stay blocked on a frame that never arrives. The kind returns on cancellation instead of waiting for the channel to close.
