---
title: clickhouse
description: The clickhouse kind — SQL against a ClickHouse connection, with column filters, offset and cursor paging, datetime parameter formatting and array filters.
sidebar:
  label: clickhouse
  order: 5
---

The `clickhouse` kind runs SQL against ClickHouse. It is the [`sql`](/query/kinds/sql/) provider with the driver preset to `clickhouse`, so every option, capability and limit on that page applies. This page covers what is specific to ClickHouse.

## Connection

A [`clickhouse`](/connections/types/clickhouse/) connection, referenced as `provider.connection: connection://name`. Without one, `options.url` is an inline DSN. `options.database` switches database on the same server.

## Spec fields

The kind has no options of its own. It takes the shared ones.

| Field | YAML key | Meaning |
| --- | --- | --- |
| URL | `options.url` | Inline DSN used when no connection is referenced |
| Database | `options.database` | Overrides the database from the connection URL |

## Capabilities

Column filters, filter value lookup, a requested sort, offset and cursor paging with an exact total, and array filters. No live tail. Cursor paging needs a declared `order` ending in a unique column.

## Dialect details

- **Datetime parameters.** ClickHouse does not read RFC 3339. A `datetime` parameter that has no `template` of its own is rendered as `2006-01-02 15:04:05.999999999` in UTC before it is bound, and a value that is not RFC 3339 fails with `clickhouse datetime param ... is not RFC3339`. Set `template` on the parameter to take over the format.
- **Limit and offset** are written as literals, because ClickHouse's client-side binder does not bind them.
- **Nulls** always sort last in ClickHouse, so no explicit null term is needed.
- **Substring filters** use `lower(column) LIKE ...` with backslash escapes, because ClickHouse's `LIKE` takes no `ESCAPE` clause.
- **Array filters** test array containment once per value, combined with `OR` for the includes and `AND NOT` for each exclude.
- ClickHouse has no numbered server session. A debug run is identified by the statement's query id instead.

## Example

```yaml
profile: Requests per service
provider:
  type: clickhouse
  connection: connection://analytics
query: |
  SELECT service, count() AS requests, avg(duration_ms) AS avg_ms
  FROM http_requests
  WHERE ts >= {{.params.since}}
  GROUP BY service
params:
  - name: since
    type: datetime
    default: now-1h
columns:
  - {name: service, type: string, filter: {}}
  - {name: requests, type: number}
  - {name: avg_ms, type: number, label: Average (ms)}
order:
  - {column: requests, desc: true}
  - {column: service, unique: true}
```

## Rows

One row per result row, keyed by the selected column names, with the values the driver returns.

## Limits and gotchas

- The kind runs any SQL, including writes. Use a read-only user.
- A parameter reference must be direct and unquoted, and is bound as a value.
- A cursor is only valid for the query, filters, parameters and order it was cut from.
