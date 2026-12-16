---
title: postgrest
description: The postgrest kind — a resource path with PostgREST filters read through an HTTP connection, with the JSON array response becoming the rows.
sidebar:
  label: postgrest
  order: 7
---

The `postgrest` kind reads from a [PostgREST](https://postgrest.org) endpoint. The profile's `query` is the resource path plus PostgREST filters, and PostgREST's JSON array response becomes the rows. It is a thin HTTP read, so filtering, ordering and limiting are all written in the query in PostgREST's own syntax.

## Connection

An [`http`](/connections/types/http/) connection whose URL is the PostgREST base URL, with whatever authentication header or token the endpoint needs. Reference it as `provider.connection: connection://name`. With no connection, `options.url` is an inline base URL.

## Spec fields

| Field | YAML key | Meaning |
| --- | --- | --- |
| URL | `options.url` | Inline base URL used when no connection is referenced |
| JSONPath | `options.jsonpath` | Extracts an inner array from a wrapped response before it becomes rows |
| Query | `query` | The resource path and PostgREST filters, joined onto the base URL. A full `http://` or `https://` URL overrides the base |

## Capabilities

| Capability | Support |
| --- | --- |
| Column filters | No. The profile's own PostgREST filters do the work, and a binding would advertise controls that silently do nothing |
| Requested sort | No. Write `order=` in the query |
| Paging | Offset over the buffered result. Use PostgREST's `limit` and `offset` in the query to bound what is read |
| Live tail | No |

## Example

```yaml
profile: Kubernetes config items
provider:
  type: postgrest
  connection: connection://catalog-api
query: config_items?select=id,name,type&type=eq.{{.params.type}}&order=name.asc&limit=500
params:
  - name: type
    type: string
    default: Kubernetes
columns:
  - {name: id, type: string}
  - {name: name, type: string}
  - {name: type, type: string}
```

## Rows

PostgREST returns a JSON array of objects, and each object becomes a row keyed by its JSON fields. A single object becomes one row. An empty body is an empty result. `options.jsonpath`, for example `$.items`, selects an inner array first.

## Limits and gotchas

- A parameter is templated into the URL as text, so a value with `&`, `=` or `#` changes the request. Constrain a parameter with `options` or a type when it comes from a caller.
- The response body is capped at 25 MiB by default. A larger body fails with an error that names the property `query.http.body.max_size_bytes`, which raises the cap.
- The request sends `Accept: application/json`. Any status other than a 2xx fails with the status and the first 500 bytes of the body.
- The kind does not check the response's content type, unlike [`http`](/query/kinds/http/).
