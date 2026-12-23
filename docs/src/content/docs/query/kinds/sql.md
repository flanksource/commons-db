---
title: sql
description: The dialect-generic SQL kind and the shared engine behind postgres, mysql, sqlserver, clickhouse and sqlite — options, filtering, paging, SQL programs and gotchas.
sidebar:
  label: sql
  order: 1
---

The `sql` kind runs the SQL in a profile's `query` against a database and returns one row per result row. It is the dialect-generic form of the kinds [`postgres`](/query/kinds/postgres/), [`mysql`](/query/kinds/mysql/), [`sqlserver`](/query/kinds/sqlserver/), [`clickhouse`](/query/kinds/clickhouse/) and [`sqlite`](/query/kinds/sqlite/). They are one provider registered under six keys, and the five named keys preset the driver. With `provider.type: sql` the driver comes from `options.type` or from the stored connection, which is only known once the connection is hydrated. Everything on this page applies to all six, and each dialect page adds what differs.

## Connection

A stored connection of the matching type: [`postgres`](/connections/types/postgres/), [`mysql`](/connections/types/mysql/), [`sql_server`](/connections/types/sql-server/), [`clickhouse`](/connections/types/clickhouse/) or [`sqlite`](/connections/types/sqlite/). Reference it as `provider.connection: connection://name`. With no stored connection, `options.url` is an inline DSN, and `options.type` says which driver it is for. An inline URL with no type is read as `postgres`.

## Options

| Field | YAML key | Meaning |
| --- | --- | --- |
| Type | `options.type` | The driver: `postgres`, `mysql`, `sql_server`, `clickhouse` or `sqlite`. Only needed under `sql`. Any other value is refused |
| URL | `options.url` | An inline DSN used when no stored connection is referenced |
| Database | `options.database` | Switches to another database on the connection's server. Overrides the one in the connection URL |
| Partitions | `options.partitions` | Reads one query over several SQLite files that share a schema. Exclusive with a connection and `url`. See [sqlite](/query/kinds/sqlite/) |

The profile's `query` is the SQL. It may reference parameters, which are bound as values and not interpolated. See [Parameters](#parameters).

## Capabilities

| Capability | Support |
| --- | --- |
| Column filters | Yes. Applied in the database, on the query's result columns |
| Filter value lookup | Yes. Distinct values of a bound column, with an exact count |
| Requested sort | Yes. The order reaches the statement as `ORDER BY` |
| Paging | Offset and cursor. Cursor paging needs a declared `order` that ends in a unique column |
| Total | Exact, unless the request sets `SkipTotal` |
| Array filters | Yes, on every dialect. The engine probes the backend's capability before using them |
| Live tail | No |

The engine does not derive an order for SQL. A profile that should page by cursor, or sort, declares `order`. See [filters, ordering and paging](/query/filters-paging/).

## How a page is read

Your statement becomes a CTE, and the engine selects from it. This is what lets a filter apply to an aliased expression by the name the table already displays, without knowing which table the alias came from. The wrapper:

- applies the column filters as a `WHERE` over the CTE's output columns, which must each be a plain column name;
- adds a keyset predicate after the last row's sort keys when resuming a cursor;
- restates the declared order on the wrapper, because selecting from a CTE does not guarantee the CTE's own `ORDER BY` survives;
- reads one row more than the limit to learn whether there is a next page;
- adds `COUNT(*) OVER ()` as a hidden column to report the exact total in the same statement, so the count cannot disagree with the rows it describes. The column is removed before the row reaches a caller.

A window count materializes the whole filtered result before the first row is emitted. An export waives the total with `SkipTotal` and gets a walk that streams, with its ceiling pushed down so the database stops where the export does.

## Parameters

The SQL kinds parse the statement and replace each direct, unquoted parameter reference with a bound value. Write `WHERE total_cents >= {{.params.min_total}}` and never put the reference in quotes. A `list` parameter expands into separately bound values. A parameter of type `identifier` names a database, schema, table or column and is quoted for the dialect, never bound. A reference to a parameter with no value is an error, and so is a query that contains template syntax but no direct reference. A query that contains the reserved marker prefix `__cdb_query_param_` is refused.

## Example

```yaml
profile: Recent orders
provider:
  type: postgres
  connection: connection://orders-db
query: |
  SELECT order_ref, tenant, total_cents, created_at
  FROM orders
  WHERE created_at >= {{.params.since}}
params:
  - name: since
    type: datetime
    default: now-24h
columns:
  - {name: order_ref, type: string}
  - {name: tenant, type: string, filter: {}}
  - {name: total_cents, type: number, label: Total (cents)}
  - {name: created_at, type: datetime, kind: timestamp}
order:
  - {column: created_at, desc: true}
  - {column: order_ref, unique: true}
```

## Rows

A row is a map from each result column's name to the value the driver returned for it. Names are exactly the names the statement selects, so alias what you need. With no `columns`, every selected column is output. A multi-statement program returns the rows of its last result set that has columns.

## SQL programs

A statement that is anything other than a single read-only query is a **program**, and runs as written instead of being wrapped for paging. A query is a program when it contains a `GO` separator line, when the dialect's parser cannot read it as one statement, when its one statement is not a `SELECT`, `UNION`, `INTERSECT` or `EXCEPT`, or when it writes, such as `SELECT ... INTO` or a write inside a CTE.

A program runs batch by batch, in order, on one session, so `SET` options and temporary tables carry from one batch to the next. It is not wrapped in a transaction. Each batch commits as its own statements dictate, as under `sqlcmd`, and a program that wants atomicity says `BEGIN TRANSACTION` itself. The first failing batch stops the run. Every batch's result sets are kept in order on the result's `Batches`, and server messages such as `PRINT` output are reported to a batch observer while it runs.

A program runs once, so paging, sorting, filtering and cursors are refused with an error instead of being ignored. Read it whole with `Execute`.

## Limits and gotchas

- The provider runs whatever SQL the profile holds, including writes. Give a profile that other people can edit a read-only database login.
- Filters apply to the CTE's output columns, so a filter field must be a plain column name. A name that is not a plain identifier is refused.
- A filter on a field the query does not select fails in the database, not in the engine.
- Offset paging costs the database the skipped rows unless it pushes the skip down. Prefer cursor paging for deep walks.
- A cursor is only valid for the query, filters, parameters and order it was cut from. See [filters, ordering and paging](/query/filters-paging/).
- An `order` that ends in a column that is not actually unique pages as unstably as no order, and the engine cannot check it.
