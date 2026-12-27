---
title: sqlserver
description: The sqlserver kind — T-SQL against a SQL Server connection, with column filters, OFFSET FETCH paging, GO-separated programs and array filters over OPENJSON.
sidebar:
  label: sqlserver
  order: 4
---

The `sqlserver` kind runs T-SQL against Microsoft SQL Server. It is the [`sql`](/query/kinds/sql/) provider with the driver preset to `sql_server`, so every option, capability and limit on that page applies. This page covers what is specific to SQL Server.

## Connection

A [`sql_server`](/connections/types/sql-server/) connection, referenced as `provider.connection: connection://name`. Without one, `options.url` is an inline DSN. `options.database` switches database on the same server. The registry key is `sqlserver`, and the driver name in `options.type` under `provider.type: sql` is `sql_server`.

## Spec fields

The kind has no options of its own. It takes the shared ones.

| Field | YAML key | Meaning |
| --- | --- | --- |
| URL | `options.url` | Inline DSN used when no connection is referenced |
| Database | `options.database` | Overrides the database from the connection URL |

## Capabilities

Column filters, filter value lookup, a requested sort, offset and cursor paging with an exact total, array filters, and SQL programs. No live tail. Cursor paging needs a declared `order` ending in a unique column.

## Dialect details

- T-SQL spells paging `OFFSET n ROWS FETCH NEXT m ROWS ONLY`, and it takes `OFFSET` only after an `ORDER BY`. A page with no declared order gets `ORDER BY (SELECT NULL)`, which claims no order. The limit and offset are written as literals, because T-SQL refuses to parameterize `FETCH NEXT`.
- T-SQL cannot write `NULLS LAST`, so a nulls-last order is spelled with a leading `CASE WHEN column IS NULL THEN 1 ELSE 0 END` term.
- A substring filter escapes `[` as well as `%`, `_` and the escape character, because T-SQL reads `[` as the start of a character class.
- Array filters expand a JSON array with `OPENJSON` and `CROSS APPLY`, matching string members only.
- A line holding only `GO` splits a program into batches, as under `sqlcmd`. `GO 5` repeats the batch five times. A `GO` inside a string or a comment is text. A program that holds only `GO` separators is refused.
- A program's batches run through the driver's message loop, so each result set, `PRINT` and low-severity `RAISERROR` text, and every error the server raised are reported in order. T-SQL often continues past an error, so the loop drains the batch and then fails with every error it saw.
- A debug run records which server session ran the statement, using `@@SPID`. Seeing other sessions needs `GRANT VIEW SERVER STATE TO <login>`.

## Example

```yaml
profile: Failed agent jobs
provider:
  type: sqlserver
  connection: connection://msdb
query: |
  SELECT j.name AS job, h.run_date, h.run_time, h.message
  FROM msdb.dbo.sysjobhistory h
  JOIN msdb.dbo.sysjobs j ON j.job_id = h.job_id
  WHERE h.run_status = 0 AND h.step_id = 0
columns:
  - {name: job, type: string, filter: {}}
  - {name: run_date, type: number}
  - {name: run_time, type: number}
  - {name: message, type: string}
order:
  - {column: run_date, desc: true}
  - {column: run_time, desc: true}
  - {column: job, unique: true}
```

## Rows

One row per result row, keyed by the selected column names, with the values the driver returns. A program returns the rows of its last result set that has columns, and every batch's results on `Batches`.

## Limits and gotchas

- T-SQL rejects a bare `ORDER BY` inside a CTE. Because the engine wraps your statement as a CTE once a column filter applies, a statement that ran unfiltered can stop running the moment a filter is added. The error says so: move the `ORDER BY` out of the query, or add `OFFSET 0 ROWS` to it. The `order` on the profile is restated on the wrapper, so you do not lose the order.
- A program is anything other than a single read-only query. `EXEC`, temporary tables and `GO` all make one. A program runs once and refuses paging, sorting, filtering and cursors.
- The kind runs any T-SQL, including writes. Use a read-only login.
- The `sqlserver-xevent` kind, which captures live statements through Extended Events, is registered by the `tracing` module. See [streaming and sessions](/query/streaming/).
