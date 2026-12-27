---
title: bigquery
description: The bigquery kind — standard SQL against BigQuery, with each result row mapped to a log line through a field mapping.
sidebar:
  label: bigquery
  order: 15
---

The `bigquery` kind runs standard SQL against BigQuery and maps each result row to a log line. It is for tables that hold logs or events, read with the same row shape as the other log kinds.

## Connection

A [`google_cloud`](/connections/types/google-cloud/) connection, referenced as `provider.connection: connection://name`. The project comes from the connection, or from `options.project`.

## Spec fields

| Field | YAML key | Meaning |
| --- | --- | --- |
| Project | `options.project` | Overrides the project carried by the connection |
| Mapping | `options.mapping` | Names the columns that carry the message, timestamp and severity. See below |
| Query | `query` | The standard SQL statement |

The kind takes no `start`, `end` or `limit` option. The request carries only a query, so a profile's time parameters have to appear in the SQL itself.

## Capabilities

| Capability | Support |
| --- | --- |
| Column filters | No native filters. Filter in the SQL |
| Requested sort | No. Sort in the SQL |
| Paging | Offset over the buffered result |
| Live tail | No |

## Example

```yaml
profile: Application events
render: logs
provider:
  type: bigquery
  connection: connection://gcp
  options:
    mapping:
      timestamp: [event_time]
      message: [text]
      severity: [level]
query: |
  SELECT event_time, text, level, service
  FROM `acme-analytics.logs.app_events`
  WHERE event_time >= TIMESTAMP_SUB(CURRENT_TIMESTAMP(), INTERVAL 1 HOUR)
  ORDER BY event_time DESC
  LIMIT 500
columns:
  - name: timestamp
    type: datetime
  - name: severity
    type: status
  - name: service
  - name: message
```

## Rows

Each row is a log line with `timestamp`, `message`, `severity` and the other columns the mapping did not consume, which become columns of the row. The mapping decides which result column feeds which log field, and each of its keys, `id`, `message`, `timestamp`, `host`, `severity`, `source` and `ignore`, is a list of column names to try, in order.

## Limits and gotchas

- Set `options.mapping`. The kind has no default mapping to fall back on, so with none, every row's message becomes the whole row, stringified.
- The read is buffered, and BigQuery bills for the bytes the statement scans. Each page request runs the statement again, so put a `LIMIT` and a time predicate in it.
- There is no time range option. A time window has to be in the SQL, for example from a parameter templated into the statement.
