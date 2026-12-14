---
title: cloudwatch
description: The cloudwatch kind — CloudWatch Logs Insights queries against a log group, returning one row per log line.
sidebar:
  label: cloudwatch
  order: 12
---

The `cloudwatch` kind runs a CloudWatch Logs Insights query against one log group and returns one row per result line. For CloudWatch metrics, use [`cloudwatchmetrics`](/query/kinds/cloudwatchmetrics/).

## Connection

An [`aws`](/connections/types/aws/) connection, referenced as `provider.connection: connection://name`. The region comes from the connection, or from `options.region`.

## Spec fields

| Field | YAML key | Meaning |
| --- | --- | --- |
| Log group | `options.logGroup` | Required. The log group the Insights query runs against |
| Region | `options.region` | Overrides the region carried by the connection |
| Endpoint | `options.endpoint` | Points the client at something other than the regional AWS endpoint, such as a VPC endpoint or LocalStack |
| Start | `options.start` | The start of the range, an absolute time or date math. Defaults to `now-1h` |
| End | `options.end` | The end of the range. Defaults to now |
| Limit | `options.limit` | The most results to return, as a string such as `"500"` |
| Mapping | `options.mapping` | Maps result fields onto the row's columns. See below |
| Query | `query` | The Insights query |

Insights requires a bounded range, so the kind defaults `start` to `now-1h`. A profile that omitted it would otherwise fail inside the SDK. `options.logGroup` and the other options are templated with the profile's parameters, so a parameter can choose the log group.

## Capabilities

| Capability | Support |
| --- | --- |
| Column filters | No native filters. Filter in the Insights query |
| Requested sort | No. Sort in the query |
| Paging | Offset over the buffered result |
| Live tail | No |

A parameter that declares `field` is refused on this kind, because it compiles no server-side filters and an excluded value would be dropped. Template the parameter into the Insights query or the log group instead.

## Example

```yaml
profile: Lambda Logs
render: logs
provider:
  type: cloudwatch
  connection: connection://aws
  options:
    logGroup: /aws/lambda/{{.params.function}}
    start: "{{.params.since}}"
    limit: "500"
query: fields @timestamp, @message, @logStream | sort @timestamp desc
params:
  - name: function
    label: Function
    type: string
    required: true
  - name: since
    label: Since
    type: string
    default: now-1h
columns:
  - name: timestamp
    label: Time
    type: datetime
  - name: level
    label: Level
    type: status
    cel: 'has(row.severity) ? row.severity : "info"'
  - name: source
    label: Log stream
  - name: message
    label: Message
```

## Rows

Rows are keyed `timestamp` and `message`. The default mapping reads `@timestamp` into `timestamp`, `@message` into `message`, `@logStream` into `source` and `@ptr` into the line's `id`, and ignores `@log`. The other columns appear when the line has them: `hash`, `severity`, `host`, and any further Insights field as a column. `options.mapping` overrides the mapping. Each of its keys, `id`, `message`, `timestamp`, `host`, `severity`, `source` and `ignore`, is a list of result field names to try, in order.

## Limits and gotchas

- The read is buffered. Each page request runs the Insights query again and incurs CloudWatch Logs query charges, so bound it with `limit` and a narrow range.
- Insights returns the fields the query selects. A `fields` clause that omits `@message` leaves a row with no message.
- The query is started with the range in epoch seconds and polled until Insights reports it complete, so a slow query holds the request open.
