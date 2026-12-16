---
title: azureloganalytics
description: The azureloganalytics kind — KQL queries against an Azure Monitor Log Analytics workspace, returning one row per result row.
sidebar:
  label: azureloganalytics
  order: 14
---

The `azureloganalytics` kind runs a KQL (Kusto) query against an Azure Monitor Log Analytics workspace and returns one row per result row. The profile's `query` is the KQL.

## Connection

An [`azure`](/connections/types/azure/) connection, referenced as `provider.connection: connection://name`. The workspace is named in the options, not in the connection.

## Spec fields

| Field | YAML key | Meaning |
| --- | --- | --- |
| Workspace | `options.workspaceID` | Required. The Log Analytics workspace the query runs against |
| Start | `options.start` | The start of the range, an absolute time or date math |
| End | `options.end` | The end of the range |
| Limit | `options.limit` | The most rows to return, as a string such as `"500"` |
| Mapping | `options.mapping` | Maps result columns onto the row's columns. See below |
| Query | `query` | The KQL query |

## Capabilities

| Capability | Support |
| --- | --- |
| Column filters | No native filters. Filter in the KQL |
| Requested sort | No. Sort in the KQL |
| Paging | Offset over the buffered result |
| Live tail | No |

A parameter that declares `field` is refused on this kind. Template the value into the KQL instead, for example into a `where` clause.

## Example

```yaml
profile: Azure Activity Logs
render: logs
provider:
  type: azureloganalytics
  connection: connection://azure
  options:
    workspaceID: "{{.params.workspace}}"
    start: "{{.params.since}}"
    limit: "500"
query: |
  AzureActivity
  | where Level == "{{.params.level}}"
  | project TimeGenerated, Level, OperationName, Caller, ResourceGroup
  | top 500 by TimeGenerated desc
params:
  - name: workspace
    label: Workspace ID
    type: string
    required: true
  - name: level
    label: Level
    type: enum
    default: Error
    options: [Error, Warning, Informational]
  - name: since
    label: Since
    type: string
    default: now-24h
columns:
  - name: timestamp
    label: Time
    type: datetime
  - name: severity
    label: Level
    type: status
  - name: source
    label: Operation
  - name: message
    label: Message
```

## Rows

Rows are keyed `timestamp` and `message`, with `severity`, `host`, `source`, `hash` and any further result columns when the row has them. The default mapping already knows Azure Monitor's column names and tries these in order:

| Column | Columns tried |
| --- | --- |
| `timestamp` | `TimeGenerated`, `Timestamp` |
| `message` | `Message`, `RenderedDescription`, `ResultDescription` |
| `severity` | `SeverityLevel`, `Level`, `EventLevelName` |
| `host` | `Computer`, `_ResourceId` |
| `source` | `Source`, `Category`, `OperationName` |

`options.mapping` is only needed for a table that departs from these. Its keys are `id`, `message`, `timestamp`, `host`, `severity`, `source` and `ignore`, and each is a list of column names to try, in order.

## Limits and gotchas

- The read is buffered, so each page request runs the KQL again. Put a `top` or `take` in the query and bound the range.
- The `where Level == "{{.params.level}}"` form interpolates text into the KQL. Constrain a parameter that comes from a caller with `options` or a type.
