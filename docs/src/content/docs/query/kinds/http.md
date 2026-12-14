---
title: http
description: The http kind — one HTTP request through an HTTP connection, with the JSON response, or a path inside it, becoming the rows.
sidebar:
  label: http
  order: 19
---

The `http` kind sends one HTTP request and reads the JSON response as rows. A JSON array of objects becomes one row per object, and a single JSON object becomes one row. It is the generic kind for any JSON API that has no kind of its own.

## Connection

An [`http`](/connections/types/http/) connection, referenced as `provider.connection: connection://name`. It supplies the base URL, authentication, headers, TLS and proxy settings, and the client's traffic is captured under the `http` feature. With no connection, `options.url` is an inline base URL.

The profile's `query` is the path. A relative path is joined onto the base URL. A `query` that starts with `http://` or `https://` is used as the whole URL and overrides the base. With no `query`, the base URL is requested as is. A request with no URL at all fails with `http query url is required`.

## Spec fields

| Field | YAML key | Meaning |
| --- | --- | --- |
| URL | `options.url` | Inline base URL used when no connection is referenced |
| Method | `options.method` | `GET` (default), `DELETE`, `POST`, `PUT` or `PATCH`, case-insensitive. Any other method is refused |
| Body | `options.body` | The request body, sent only by `POST`, `PUT` and `PATCH` |
| JSONPath | `options.jsonpath` | Extracts an inner array or object from a wrapped response, for example `$.Traces` for `{"Traces": [...]}` |
| Query | `query` | The request path, or a full URL |

## Capabilities

| Capability | Support |
| --- | --- |
| Column filters | No. Put filters in the path or the body |
| Requested sort | No |
| Paging | Offset over the buffered result |
| Live tail | No |

## Example

```yaml
profile: HTTP Status
provider:
  type: http
  connection: connection://status-api
query: /status
columns:
  - name: service
    type: string
  - name: status
    type: status
  - name: latency_ms
    type: number
    format: duration
```

A search with a parameter and a request body:

```yaml
profile: Open incidents
provider:
  type: http
  connection: connection://incident-api
  options:
    method: POST
    body: '{"status":"open","team":"{{.params.team}}"}'
    jsonpath: $.results
query: /v2/incidents/search
params:
  - name: team
    type: enum
    options: [platform, payments, data]
columns:
  - {name: id, type: string}
  - {name: title, type: string}
  - {name: severity, type: status}
```

## Rows

Each JSON object becomes a row keyed by its fields, with nested objects kept as nested values that CEL columns and `jsonpath` columns can read. An empty body gives no rows. `options.jsonpath` is applied to the whole body before it is turned into rows.

## Limits and gotchas

- The response must have a JSON content type. Anything else fails with `http response content-type is not json: <type>`, naming `<empty>` when the header is missing.
- A status other than a 2xx fails with the status and the first 500 bytes of the body.
- The body is capped at 25 MiB by default. A larger body fails with an error that names `query.http.body.max_size_bytes`, the property that raises the cap.
- A parameter templated into the path or the body is interpolated as text, so a value with `&`, `"` or `/` changes the request. Constrain caller-supplied values with a type or `options`.
- The read is buffered, so each page request sends the request again. A `POST` search is sent once per page.
