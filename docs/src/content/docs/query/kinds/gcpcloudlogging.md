---
title: gcpcloudlogging
description: The gcpcloudlogging kind — a Cloud Logging filter expression evaluated over a project, returning one row per log entry.
sidebar:
  label: gcpcloudlogging
  order: 13
---

The `gcpcloudlogging` kind runs a Google Cloud Logging filter expression and returns one row per log entry. The profile's `query` is the filter, written in the Logging query language.

## Connection

A [`google_cloud`](/connections/types/google-cloud/) connection, referenced as `provider.connection: connection://name`. The project comes from the connection, or from `options.project`.

## Spec fields

| Field | YAML key | Meaning |
| --- | --- | --- |
| Project | `options.project` | Overrides the project carried by the connection |
| Start | `options.start` | The start of the range, an absolute time or date math |
| End | `options.end` | The end of the range |
| Limit | `options.limit` | The most entries to return, as a string such as `"500"` |
| Mapping | `options.mapping` | Maps entry fields onto the row's columns. See below |
| Query | `query` | The Cloud Logging filter |

## Capabilities

| Capability | Support |
| --- | --- |
| Column filters | No native filters. Put the predicates in the filter expression |
| Requested sort | No |
| Paging | Offset over the buffered result |
| Live tail | No |

## Example

```yaml
profile: GKE errors
render: logs
provider:
  type: gcpcloudlogging
  connection: connection://gcp
  options:
    start: "{{.params.since}}"
    limit: "500"
query: resource.type="k8s_container" AND severity>=ERROR
params:
  - name: since
    type: string
    default: now-1h
columns:
  - name: timestamp
    label: Time
    type: datetime
  - name: severity
    label: Level
    type: status
  - name: host
    label: Container
  - name: message
    label: Message
```

## Rows

Rows are keyed `timestamp` and `message`, with `severity`, `source`, `host`, `hash` and any further fields as columns when the entry has them. The default mapping tries these entry fields in order:

| Column | Fields tried |
| --- | --- |
| `message` | `message`, `msg`, `textPayload` |
| `timestamp` | `timestamp`, `@timestamp`, `lastTimestamp` |
| `severity` | `severity`, `level` |
| `source` | `logName`, `source` |
| `host` | `resource.instance_id`, `resource.pod_name`, `resource.container_name` |

`options.mapping` overrides any of these. Its keys are `id`, `message`, `timestamp`, `host`, `severity`, `source` and `ignore`, and each is a list of field names to try, in order.

## Limits and gotchas

- The read is buffered, so each page request runs the filter again. Bound it with `limit` and a range.
- A `field:` on a parameter is refused, because the kind compiles no server-side column filters. Template the parameter into the filter instead.