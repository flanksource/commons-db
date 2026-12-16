---
title: cloudwatchmetrics
description: The cloudwatchmetrics kind — CloudWatch metrics by explicit identity, Metrics Insights or metric SQL over a range, paged from a snapshot.
sidebar:
  label: cloudwatchmetrics
  order: 9
---

The `cloudwatchmetrics` kind reads Amazon CloudWatch metrics over a time range through `GetMetricData`. It has three languages: explicit metric identities, a Metrics Insights query, and metric SQL, where the SQL's `FROM` names a metric.

## Connection

An [`aws`](/connections/types/aws/) connection, referenced as `provider.connection: connection://name`. With no connection, AWS's default credential chain applies, and the region comes from `options.region` or `AWS_REGION`. AWS metric reads incur the normal AWS charges.

## Spec fields

| Field | YAML key | Meaning |
| --- | --- | --- |
| Language | `options.language` | `metrics` (default, explicit identities), `metrics-insights` (the query is a Metrics Insights query) or `sql` (metric SQL). Any other value is refused |
| Region | `options.region` | Overrides the region carried by the connection |
| Endpoint | `options.endpoint` | Points the client somewhere other than the regional AWS endpoint, such as a VPC endpoint or LocalStack |
| Range | `options.range` | Required. `start`, `end` and `step`, where `step` becomes the CloudWatch period |
| Namespace | `options.namespace` | Scopes metric SQL discovery, and the identities matched by name |
| Statistic | `options.statistic` | Each identity's default statistic. Defaults to `Average` |
| Unit | `options.unit` | Each identity's default unit. It selects the unit published to CloudWatch and performs no conversion. Must be a standard CloudWatch unit |
| Metrics | `options.metrics` | Explicit identities: `name`, `namespace`, `dimensions`, and an optional `statistic` and `unit` that override the defaults |
| Dimensions | `options.dimensions` | Narrows discovery. SQL predicates still decide the returned rows |
| Concurrency | `options.concurrency` | Parallel `GetMetricData` batches, 1 to 32. Defaults to 4 |
| Labels | `labels` (profile level) | For SQL: maps each SQL column name to a CloudWatch dimension, such as `db_instance: DBInstanceIdentifier` |

The range is validated against CloudWatch's rules. The step must be whole seconds. A range starting more than 455 days ago is refused. A period under 60 seconds is only valid for a range within three hours and a period of 1, 5, 10, 20 or 30. At or above 60 seconds the period must be a multiple of 60 seconds, of 300 for data older than 15 days, or of 3600 for data older than 63 days. Metrics Insights needs a query, at most two weeks of history and a period of at least 60 seconds.

## Capabilities

| Capability | Support |
| --- | --- |
| Column filters | No native filters. Put predicates in the SQL |
| Requested sort | Yes |
| Paging | Offset and cursor, over a snapshot. Cursor paging needs a declared `order` ending in a unique column |
| Live tail | No |

## Example

```yaml
profile: rds-sqlserver-metrics
provider:
  type: cloudwatchmetrics
  connection: connection://aws
  options:
    language: sql
    namespace: AWS/RDS
    statistic: Average
    range: {start: now-6h, end: now, step: 60s}
labels:
  db_instance: DBInstanceIdentifier
columns:
  - {name: db_instance, type: string}
  - {name: metric, type: string}
  - {name: avg, type: number}
  - {name: p95, type: number}
order:
  - {column: db_instance}
  - {column: metric, unique: true}
query: |
  SELECT db_instance, 'cpu_usage' AS metric,
         avg(value) AS avg, percentile(value, 95) AS p95
  FROM CPUUtilization
  GROUP BY db_instance
  ORDER BY db_instance
```

## Rows

With `metrics` or `metrics-insights`, each row is one sample with `time`, `value`, `metric_name`, `metric_namespace`, `statistic` and `unit`, plus one column per dimension. With `sql`, rows are whatever the statement selects, from the columns `time`, `value` and the profile's `labels` columns.

## Limits and gotchas

- SQL needs either explicit `metrics` identities or a `namespace`. Without a namespace, SQL discovery fails with `CloudWatch SQL requires namespace`.
- Discovery with `ListMetrics` omits inactive and recently created metrics, so the result carries a notice. Configure explicit identities for historical completeness.
- Metric batches hold up to 500 queries and follow continuation tokens. Cancellation and SDK retries apply to every batch. A terminal partial response, a missing query completion, a repeated continuation token and a backend message all fail the query, so a partial answer is never returned as complete.
- Counter expressions such as `rate` need Prometheus. They fail here with `counter expressions require prometheus`.
- Paging uses the same temporary SQLite snapshot as [`prometheus`](/query/kinds/prometheus/), stored under `.tmp/metric-results` in the working directory.
- The statistics on a row are over the returned evaluation samples, so they depend on the step. A step is never silently coarsened.
