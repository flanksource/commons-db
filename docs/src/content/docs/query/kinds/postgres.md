---
title: postgres
description: The postgres kind — SQL against a PostgreSQL connection, with column filters, offset and cursor paging, and array filters over jsonb.
sidebar:
  label: postgres
  order: 2
---

The `postgres` kind runs SQL against PostgreSQL. It is the [`sql`](/query/kinds/sql/) provider with the driver preset to `postgres`, so every option, capability and limit on that page applies. This page covers what is specific to PostgreSQL.

## Connection

A [`postgres`](/connections/types/postgres/) connection, referenced as `provider.connection: connection://name`. Without one, `options.url` is an inline `postgres://` DSN. `options.database` switches database on the same server.

## Spec fields

The kind has no options of its own. It takes the shared ones: `options.url`, `options.database`, and `options.type`, which is redundant here.

| Field | YAML key | Meaning |
| --- | --- | --- |
| URL | `options.url` | Inline DSN used when no connection is referenced |
| Database | `options.database` | Overrides the database from the connection URL |

## Capabilities

Column filters, filter value lookup, a requested sort, offset and cursor paging with an exact total, and array filters. No live tail. Cursor paging needs a declared `order` ending in a unique column.

## Dialect details

- PostgreSQL sorts nulls as the largest value, so a descending order puts them first by default. The engine writes `NULLS FIRST` or `NULLS LAST` explicitly wherever the default differs from what the order needs, so a cursor's null handling is the same on every dialect.
- A filter's case-insensitive substring match is built from `lower(column) LIKE ... ESCAPE '!'` rather than `ILIKE`, which is PostgreSQL-only.
- Array filters expand a `jsonb` array with `jsonb_array_elements`, and non-string members are ignored because filter values are strings. A SQL `NULL` and an empty array hold no values, so an exclusion keeps both. The engine checks the backend's array-filter capability before it uses them.
- A debug run records which server session ran the statement, using `pg_backend_pid()`, so a long statement can be matched to its server activity.

## Example

```yaml
profile: Slow statements
provider:
  type: postgres
  connection: connection://app-db
query: |
  SELECT pid, usename, state,
         EXTRACT(EPOCH FROM (now() - query_start)) AS running_seconds,
         query
  FROM pg_stat_activity
  WHERE state <> 'idle' AND query_start < now() - ({{.params.min_seconds}} * interval '1 second')
params:
  - name: min_seconds
    type: number
    default: 5
columns:
  - {name: pid, type: number}
  - {name: usename, label: User, type: string, filter: {}}
  - {name: state, type: string, filter: {}}
  - {name: running_seconds, type: number}
  - {name: query, type: string}
order:
  - {column: running_seconds, desc: true}
  - {column: pid, unique: true}
```

## Rows

One row per result row, keyed by the selected column names. PostgreSQL's value types arrive as the driver's Go types.

## Limits and gotchas

- The kind runs any SQL, including writes. Use a read-only login.
- A parameter reference must be direct and unquoted. `interval '{{.params.x}} seconds'` is refused, which is why the example multiplies a bound number by an interval.
- `COUNT(*) OVER ()` is how the exact total is computed, so the database materializes the filtered result before the first row. Exports waive it.
