---
title: sqlite
description: The sqlite kind — SQL against a SQLite file connection, or one query over a set of partition files that share a schema, merged into one ordered, cursor-paged result.
sidebar:
  label: sqlite
  order: 6
---

The `sqlite` kind runs SQL against SQLite. It is the [`sql`](/query/kinds/sql/) provider with the driver preset to `sqlite`, so every option, capability and limit on that page applies. It is also the one dialect that can read **partitions**: several SQLite files with the same schema, such as one file per day or per tenant, read as one result.

Importing `github.com/flanksource/commons-db/query/providers/sqlite` registers this kind alone, so a host that only needs SQLite-backed record stores can enable it without the cloud providers.

## Connection

A [`sqlite`](/connections/types/sqlite/) connection, referenced as `provider.connection: connection://name`. Without one, `options.url` is an inline DSN. With `options.partitions`, neither a connection nor `url` may be set, because the partitions name the files to read.

## Spec fields

| Field | YAML key | Meaning |
| --- | --- | --- |
| URL | `options.url` | Inline DSN used when no connection is referenced |
| Database | `options.database` | Overrides the database from the connection URL |
| Partitions | `options.partitions` | Reads the query over several files and merges their rows. Exclusive with a connection and `url` |
| Files | `options.partitions.files` | The partitions, listed explicitly. Exclusive with `glob`, and a file may not be listed twice |
| Glob | `options.partitions.glob` | Matches the partitions, with `**` for any depth. A glob that matches no files is an error |
| Labels | `options.partitions.labels` | A regular expression over each partition's path whose named groups become constant columns of that partition's rows. Every partition must match it |
| Immutable | `options.partitions.immutable` | Opens every partition with `immutable=1`, so SQLite skips all locking. Only correct for sealed files nothing writes again |
| Concurrency | `options.partitions.concurrency` | How many partitions are read at once. Zero means 8 |

## Capabilities

Column filters, filter value lookup, a requested sort, offset and cursor paging with an exact total, and array filters. No live tail. Cursor paging needs a declared `order` ending in a unique column. SQLite runs in process, so a debug run records no server session.

## Partitions

Each partition is opened read-only through its own client, and the query runs in every file.

- **Row queries.** Each partition's rows are merged in order into one cursor-paged result. A unique `id` only has to be unique inside one file, because the merge breaks ties across files by partition, so declaring it unique is still a total order.
- **Labels.** A `labels` group such as `dt=(?P<dt>[0-9-]+)` makes `dt` a column of every row. An exact-value filter on a label column skips the partitions it excludes without opening them. Any other filter, or a filter on a stored column, runs as SQL in every partition.
- **Decomposable aggregates.** A query that aggregates with only `count`, `sum`, `total`, `min`, `max` and `avg` has each partition compute partial aggregates, and a final query combines them.
- **Other aggregates.** A query that uses anything else, such as `median`, `DISTINCT` or a window function, gathers each partition's filtered rows into a workspace and runs once over all of them.
- A partition set that resolves to no files is an error, because a read over no files names a layout that does not exist, and an empty table would hide that.

## Example

One SQLite file per day, all with the same `events` table. The query runs in every file, and the rows merge into one ordered, cursor-paged result.

```yaml
profile: events-by-day
provider:
  type: sqlite
  options:
    partitions:
      glob: .data/events/dt=*/events.sqlite
      labels: 'dt=(?P<dt>[0-9-]+)'
columns:
  - {name: dt, type: string, filter: {}}
  - {name: id, type: number}
  - {name: service, type: string, filter: {}}
order:
  - {column: dt, desc: true}
  - {column: id, unique: true}
query: SELECT id, service FROM events
```

A single file works the same way through a connection:

```yaml
profile: Local events
provider:
  type: sqlite
  connection: connection://local-events
query: SELECT id, service, created_at FROM events
order:
  - {column: created_at, desc: true}
  - {column: id, unique: true}
```

## Rows

One row per result row, keyed by the selected column names. With partitions, each row also carries the label columns of its partition.

## Limits and gotchas

- Use `immutable: true` only for files that are sealed. SQLite skips locking for them, so a file that is still being written can be read inconsistently.
- Under `partitions`, the provider key must be a SQLite one. `provider.type: postgres` with partitions fails with `partitions are SQLite files`.
- The kind runs any SQL against a file connection, including writes. Partition files are opened read-only.
- [Result profiles](/recordresults/result-types/) read their SQLite index through this kind, so a record stream is queried with the same filters, order and paging.
