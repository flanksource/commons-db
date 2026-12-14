---
title: mysql
description: The mysql kind — SQL against a MySQL connection, with column filters, offset and cursor paging, and array filters over JSON_TABLE.
sidebar:
  label: mysql
  order: 3
---

The `mysql` kind runs SQL against MySQL. It is the [`sql`](/query/kinds/sql/) provider with the driver preset to `mysql`, so every option, capability and limit on that page applies. This page covers what is specific to MySQL.

## Connection

A [`mysql`](/connections/types/mysql/) connection, referenced as `provider.connection: connection://name`. Without one, `options.url` is an inline MySQL DSN. `options.database` switches database on the same server.

## Spec fields

The kind has no options of its own. It takes the shared ones.

| Field | YAML key | Meaning |
| --- | --- | --- |
| URL | `options.url` | Inline DSN used when no connection is referenced |
| Database | `options.database` | Overrides the database from the connection URL |

## Capabilities

Column filters, filter value lookup, a requested sort, offset and cursor paging with an exact total, and array filters. No live tail. Cursor paging needs a declared `order` ending in a unique column.

## Dialect details

- MySQL cannot write `NULLS LAST`, so the engine spells a nulls-last order with an explicit leading `CASE WHEN column IS NULL THEN 1 ELSE 0 END` term. The result is the same order every other dialect returns.
- Substring filters use `lower(column) LIKE ... ESCAPE '!'`, with `!` as the escape character because MySQL's `NO_BACKSLASH_ESCAPES` mode would change the meaning of a backslash.
- Array filters expand a JSON array with `JSON_TABLE`, matching string members only.
- A debug run records which server session ran the statement, using `CONNECTION_ID()`.

## Example

```yaml
profile: Recent signups
provider:
  type: mysql
  connection: connection://shop-db
query: |
  SELECT id, email, plan, created_at
  FROM users
  WHERE created_at >= {{.params.since}}
params:
  - name: since
    type: datetime
    default: now-7d
columns:
  - {name: id, type: number}
  - {name: email, type: string}
  - {name: plan, type: string, filter: {}}
  - {name: created_at, type: datetime, kind: timestamp}
order:
  - {column: created_at, desc: true}
  - {column: id, unique: true}
```

## Rows

One row per result row, keyed by the selected column names, with the values the driver returns.

## Limits and gotchas

- The kind runs any SQL, including writes. Use a read-only login.
- A parameter reference must be direct and unquoted, and is bound as a value.
- An exact total comes from `COUNT(*) OVER ()`, which needs MySQL's window function support, and materializes the filtered result before the first row. Exports waive it.
