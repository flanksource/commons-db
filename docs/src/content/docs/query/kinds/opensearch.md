---
title: opensearch
description: The opensearch kind — a raw query body or a structured search against an OpenSearch index, with native filters, sort, scroll or point-in-time paging, and a poll tail.
sidebar:
  label: opensearch
  order: 16
---

The `opensearch` kind runs a search against an OpenSearch index and returns one row per hit. The search is either a raw query body in `query`, or a structured `search` that the engine compiles into a body and can also resolve against the connection's index layout. It is the most capable document kind: it applies filters and sort natively, pages by `from` and `size` or by a backend cursor, looks up distinct values, and can tail.

## Connection

An [`opensearch`](/connections/types/opensearch/) connection, referenced as `provider.connection: connection://name`. The kind reads the connection's URL, its HTTP authentication and its properties:

| Connection property | Meaning |
| --- | --- |
| `index` | The index or pattern to search, used when the profile sets none. Set it to reuse a profile across connections without a connection-specific index |
| `span_layout` | A JSON string that maps this index's span fields onto the canonical span model. See [trace profiles](/query/traces/) |
| `paging_mode` | `scroll` (default) or `pit`, the backend cursor used for deep reads |
| `paging_threshold` | A string integer from `0` through `10000`, default `"10000"`. See [Paging](#paging) |

With no connection, `options.address` is an inline URL. An address or a connection URL is required.

## Spec fields

| Field | YAML key | Meaning |
| --- | --- | --- |
| Address | `options.address` | Inline OpenSearch URL used when no connection is referenced |
| Index | `options.index` | The index or pattern to search. Overrides the connection's `index` property |
| Limit | `options.limit` | The most hits to return. A string or a number |
| Search | `options.search` | A structured search specification. Exclusive with a raw `query` |
| Paging mode | `options.pagingMode` | `scroll` or `pit`. Overrides the connection |
| Paging threshold | `options.pagingThreshold` | An integer from 0 through 10000. Overrides the connection |
| Tail poll | `options.tailPoll` | How long a caught-up tail waits before asking again. Defaults to 2s |
| Tail lag | `options.tailLag` | Holds a tail's cursor that far behind now, so a late-indexed document still lands ahead of it. Defaults to none |
| Query | `query` | A raw search body as JSON, for example `{"query":{"match_all":{}}}` |
| Search (profile) | `search` | The portable structured search. See below |

A profile cannot set both a raw `query` and `provider.options.search`, and a top-level `search` excludes both. Each pair fails validation with an error that names the conflict.

## Structured search

`search` describes the body as data, so the engine can fold parameters, a time window and a limit into it, and so the same profile can move between connections.

| Key | Meaning |
| --- | --- |
| `query` | The root condition. Absent selects every document |
| `sort` | Entries of `field`, `order`, `mode`, `missing` and `unmappedType`. Empty leaves OpenSearch's default of score |
| `size`, `from` | The hit cap and skip. A `limit` role parameter overrides `size`, and `from` is rejected in a scroll context |
| `source` | Which `_source` fields come back: a boolean, a field list, or `includes` and `excludes` |
| `fields`, `storedFields` | Non-`_source` values to request on each hit |
| `trackTotalHits` | Whether the backend counts beyond 10,000 |
| `aggregations` | Preserved verbatim on a round trip. The builder never edits them |
| `timeField` | The date field that `time-from` and `time-to` parameters fold into |
| `timeFieldFormat` | `epoch_second`, `epoch_millis`, `epoch_micros` or `epoch_nanos`, for a numeric time field. Empty lets a mapped date use its native form |

A condition is a leaf on a field, or a `bool` or `nested` group over `conditions`. The operators are `term`, `terms`, `match`, `match_phrase`, `match_phrase_prefix`, `multi_match`, `prefix`, `wildcard`, `regexp`, `fuzzy`, `range`, `exists`, `ids`, `query_string`, `simple_query_string`, `nested`, `bool` and `match_all`. A condition carries `occur` (`filter` by default, `must`, `should` or `must_not`), and a range takes `gt`, `gte`, `lt` and `lte`, where date fields accept date math. A condition with `optional: true` is dropped when its parameter resolves to nothing, and `when: <param>` emits it only when that parameter has a non-empty value.

An operand is a literal or a parameter reference. The two are deliberately different:

- `{"param": "country"}` is substituted by the compiler, Lucene-escaped in a `query_string` so a supplied value can never change the query's structure, and prunes an optional condition when it is empty.
- `"{{.params.country}}-api"` is interpolated verbatim, exactly like a raw query, and fails when the parameter has no value.

```yaml
profile: Slow checkout spans
render: traces
provider:
  type: opensearch
  connection: connection://traces
search:
  size: 100
  query:
    op: bool
    conditions:
      - op: term
        field: service
        value: checkout
      - op: range
        field: duration_ms
        gte: 250
```

The top-level `search` is for `opensearch` and `opentelemetry` only. It uses canonical span field names, and a connection's layout resolves them to the index's real fields. A canonical timestamp is RFC 3339, so source units belong in the connection's `span_layout`. See [trace profiles](/query/traces/).

## Capabilities

| Capability | Support |
| --- | --- |
| Column filters | Yes. Compiled into the search body, with nested-field and tag-list support |
| Filter value lookup | Yes, from an aggregation. A text field with no keyword subfield offers none. A cardinality-based total is an estimate, not exact |
| Requested sort | Yes. The order is rendered into the body's own `sort` |
| Paging | Offset by `from` and `size`, and cursor by `search_after` or a backend cursor |
| Array filters | Yes, over native multi-valued fields |
| Live tail | Yes, by polling |

An unordered profile gets an order OpenSearch can page by. It is the search's own `sort`, else its `timeField` newest first, with `_id` appended as the unique tiebreaker. `_id` is a document value that means the same thing in every search, so a position cut from one page resumes correctly in the next without pinning anything, and it is appended and never made the leading key because a global fielddata sort on `_id` alone does not complete on a wide wildcard. A raw `query` gets no derived order, because its sort lives in JSON the engine does not parse. Declare `order` for one.

## Paging

Bounded reads at or below the requested-row threshold use normal `from` and `size` paging. Larger or unbounded complete reads use the configured backend cursor, `scroll` or `pit`. The threshold measures requested rows, not the number of matching documents, and an export ceiling describes the whole read rather than its batch size. A threshold of zero always uses the backend cursor.

```yaml
profile: Jaeger spans
provider:
  type: opensearch
  connection: connection://search
  options:
    index: jaeger-span-*
    pagingMode: pit
    pagingThreshold: 1000
query: '{"query":{"match_all":{}}}'
```

Omitted profile settings inherit from the connection. An offset continuation is stateless, and a scroll or PIT continuation retains its context, which the engine releases after the last page. Normal paging cannot pass the 10,000-row result window, so start a complete read to use scroll or PIT at greater depths. A scroll or point-in-time read reports `consistency: snapshot`.

A scroll or point-in-time holds one search context for every shard of the index, whether or not it can match, and a node allows only so many (by default 500 for scrolls and 300 for points in time). When the cluster cannot open one on every shard, the partial one is released and the read continues by its sort keys, which holds nothing in the cluster. Such a read never repeats a row, but it reads the live index: rows indexed behind the position already reached are missed. It fails if any shard does not answer. A profile without an order has no keys to continue by, so it reports the refusal instead.

The tiebreaker is `_id` and not OpenSearch's own `_shard_doc`, because `_shard_doc` is numbered inside a point in time, which would oblige every page of every profile to open one. A point in time over a dated wildcard pins a search context per shard, so a fifty-day span pins 55 against a cluster default of 300, and paging would exhaust the cluster after a handful of views.

A page's total is exact up to OpenSearch's tracking threshold, then a lower bound. It reads `gte`, never `eq`, once the count is capped, and must not be rendered as the real count.

## Rows

The shape depends on how the profile reads:

- A profile with a top-level `search`, or `render: traces`, returns raw hits. Each row holds the hit's `fields` and `_source` keys, plus `source_index`, `source_id` and `_id`. A single-valued field array is unwrapped.
- Any other profile returns log lines, with `timestamp` and `message` and `severity`, `host`, `source`, `hash` and further fields when the document has them.

## Live tail

`Stream` tails an index by re-asking for the documents written past the last one it emitted. OpenSearch has no tail, so this is a poll, every `tailPoll`, using `search_after`. It opens no point in time, because a frozen view cannot contain the documents a tail is waiting for. A document is emitted only if it is indexed before the cursor passes its instant, so one buffered past that point is skipped and nothing can tell. Set `tailLag` to leave room for ingest. A cursor cut under a different order cannot resume a tail, and fails with a message that names both orders. See [streaming and sessions](/query/streaming/).

## Limits and gotchas

- A raw `query` and a structured `search` are exclusive, and so are a raw `query` and `provider.options.search`.
- `from` and `size` stop at the 10,000-row result window. Use a complete read, or a cursor request, to go deeper.
- A wildcard `index` resolves its matching indexes when a search starts, so a rotation added after discovery is included.
- A scroll continuation holds a search context on the cluster until the walk ends or the consumer stops ranging.
- A lookup total is an estimate, and so is any count past the tracking threshold. Check `totalRelation` before showing a number as exact.
