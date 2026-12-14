---
title: prometheus
description: The prometheus kind — PromQL instant and range queries, or metric SQL over a range, returning one row per sample and paged from a snapshot.
sidebar:
  label: prometheus
  order: 8
---

The `prometheus` kind runs a PromQL query against a Prometheus-compatible server and returns one row per sample. With `options.language: sql` it runs metric SQL over a range instead: the SQL's `FROM` names a metric, and the engine fetches the samples it needs and runs the statement over them.

## Connection

A [`prometheus`](/connections/types/prometheus/) connection, referenced as `provider.connection: connection://name`. With no connection, `options.url` is an inline server address. The client's HTTP traffic is captured under the `prometheus` feature for HAR and request logging.

## Spec fields

| Field | YAML key | Meaning |
| --- | --- | --- |
| Language | `options.language` | `promql` (default) or `sql`. Any other value is refused |
| URL | `options.url` | Inline server address used when no connection is referenced |
| Range | `options.range` | A range query: `start`, `end` and `step`. Without it, PromQL runs as an instant query at the current time. SQL requires it |
| Select labels | `options.selectLabels` | Keeps only these labels as columns. Empty keeps every label |
| Labels | `labels` (profile level) | For SQL: maps each SQL column name to an upstream label |

`range.start` and `range.end` are absolute times or date math such as `now-6h`, and `range.step` is a duration such as `30s`. The step must be positive and the end must not be before the start. `query` is the PromQL expression, or the SQL statement when the language is `sql`, and is required.

## Capabilities

| Capability | Support |
| --- | --- |
| Column filters | No native filters. Put label matchers in the PromQL, or `WHERE` predicates in the SQL |
| Filter value lookup | Yes. The distinct values of a label, from `/api/v1/label/<name>/values` |
| Requested sort | Yes |
| Paging | Offset and cursor, over a snapshot. Cursor paging needs a declared `order` ending in a unique column |
| Live tail | No |

## Example

PromQL, one row per sample:

```yaml
profile: Prometheus Targets
provider:
  type: prometheus
  connection: connection://prometheus
query: up
columns:
  - {name: instance, type: string}
  - {name: job, type: string}
  - {name: value, type: number, label: Up}
```

Metric SQL over a six hour window, summarized per container:

```yaml
profile: container-metrics
provider:
  type: prometheus
  connection: connection://prometheus
  options:
    language: sql
    range: {start: now-6h, end: now, step: 30s}
labels:
  namespace: namespace
  pod: pod
  container: container
columns:
  - {name: namespace, type: string}
  - {name: pod, type: string}
  - {name: container, type: string}
  - {name: avg, type: number}
  - {name: p95, type: number}
order:
  - {column: namespace}
  - {column: pod}
  - {column: container, unique: true}
query: |
  SELECT namespace, pod, container,
         avg(value) AS avg, percentile(value, 95) AS p95
  FROM container_memory_working_set_bytes
  WHERE job = 'kubelet' AND container != ''
  GROUP BY namespace, pod, container
  ORDER BY namespace, pod, container
```

## Rows

Each row holds one column per label, as a string, plus `timestamp` (a time) and `value` (a float). An instant vector gives one row per series. A range query gives one row per series and step, the matrix flattened. A scalar gives `value` and `timestamp`, and a string result gives only `value`. Raw native histograms are rejected, so reduce them in PromQL with `histogram_quantile` or `histogram_avg`.

With `language: sql`, rows are whatever the statement selects. Samples arrive as the columns `time` and `value` plus the profile's `labels` columns, and a missing label is `NULL`. Metric SQL includes `rate(value, '5m')` and `increase(value, '5m')`, which run in Prometheus with native counter-reset handling, and the aggregates `percentile(value, 95)`, `percentile_cont(value, 0.95)` and `median(value)`.

## Limits and gotchas

- Paging reads the query once, stores the rows in a temporary SQLite file under `.tmp/metric-results` in the working directory (mode `0600`), and pages that file. Later pages carry the snapshot id in the cursor, and a request whose query, options, filters or order differ is not served from it.
- A range query is read in chunks of at most 9,999 steps, to stay under Prometheus's per-series point limit.
- A response with warnings fails the SQL path, and PromQL warnings are logged. The server's partial answer is not passed off as complete.
- `percentile` uses continuous interpolation over every non-null row in the group, uses memory proportional to the group, and depends on the configured `step`. Query range, counter window and step are separate choices, and resolution is never silently coarsened.
- A table alias in metric SQL uses one transformation and window. Use separate aliases for different transformations of one metric.
- Averaging per-instance latencies, or summing container p95 values, is not a fleet percentile. Use `histogram_quantile` over bucket rates for request latency.
