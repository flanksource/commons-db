# query

A clicky + clicky-ui app for managing **connections** and query **profiles** and
running them. `query serve` starts an embedded postgres, exposes a REST API, and
serves the web UI.

See [connection addresses and storage](../../docs/connection-storage.md) for Host/Database or URL inputs, storage layers, moving a saved connection, and the KEK status indicator.

```bash
go -C cmd/query run . serve --dev --port 8080 --profiles-dir ../../profiles
# UI:      http://localhost:8080/
# OpenAPI: http://localhost:8080/api/openapi.json
```

## Lifecycle

1. **Add connections** — DB-backed (`models.Connection`); the create form is driven
   by a polymorphic (if/then) JSON Schema keyed on the connection `type`. The
   `url`/`username`/`password`/`certificate` fields carry an
   `x-clicky-component: secret-key-selector` hint, so the form renders a
   clicky-ui `SecretKeySelector` (Secret / ConfigMap / Value) backed by
   `GET /api/v1/secrets[/preview]`; the chosen reference is stored as an
   `EnvVar` string (`secret://<name>/<key>`) and resolved at runtime.
2. **Create profiles** — stored as YAML files under `--profiles-dir`, by default `$XDG_CONFIG_HOME/flanksource/query/profiles`, which the web app and every command read and write. With `--db` set to a PostgreSQL DSN they are stored in that database's `profiles` table instead, and `serve` imports the YAML files without overwriting rows. The form is driven by the profile-setup schema. A profile
   declares a `provider`, a `query`, server-side filter `params`, and output
   `columns`.
3. **Run profiles** — `GET /api/v1/profile/{name}?<param>=<value>` validates the params, resolves their query references (`{{.params.<name>}}`), executes via the query engine, and returns the rows.

SQL parameters are driver-bound values by default. Declare a database, schema, table, or column parameter as `identifier`; qualified names are validated as plain dot-separated names and each part is quoted for the connected SQL dialect:

```yaml
profile: orders
provider:
  type: postgres
query: SELECT id, region FROM {{.params.table}} WHERE {{.params.column}} = {{.params.value}}
params:
  - name: table
    type: identifier
    default: public.orders
  - name: column
    type: identifier
    default: region
  - name: value
    type: string
    required: true
```

## Capturing HTTP and SQL from the CLI

Every `query` command takes `--har <path>` to write each provider and projection HTTP request of that command to a HAR 1.2 archive, including the requests of a command that fails. `--har-level full` (the default) keeps JSON request and response bodies; `--har-level metadata` keeps headers, query strings and timings only. Exec projection sources run their own processes and are not captured.

```sh
query --db= --profiles-dir profiles projections run projections.yaml --context-file collection.yaml --format json --har=out.har
```

`-P key=value` (repeatable, or comma-separated) sets process properties. The connection logging levels (`log.level.sql`, `log.level.sql.params`, `log.level.http`, `log.level.http.headers`, `log.level.http.request.body`, `log.level.http.response.body`, `log.level.error`, `log.level.slow`, `log.level.operation`) are read from the connection's properties first, then from `-P`, then the default. So `-Plog.level.sql=info` logs every SQL statement with its duration and row count at the default log level, and `-Plog.level.sql.params=info` adds its bound arguments, with credential-shaped values redacted. `off` disables an event.

```sh
query --db= --profiles-dir profiles -Plog.level.sql=info profiles run events --format json
```

## API

Resources are addressed by one REST endpoint; **content negotiation** selects the
representation:

| Request | Result |
| --- | --- |
| `GET /api/v1/connection` | list connections (secrets redacted) |
| `GET /api/v1/connection` + `Accept: application/schema+json` | if/then connection schema |
| `POST/PUT/DELETE /api/v1/connection[/{id}]` | create / update / delete |
| `GET /api/v1/profiles` | list profile definitions |
| `GET /api/v1/profiles` + `Accept: application/schema+json` | profile-setup schema |
| `POST /api/v1/profiles`, `PUT /api/v1/profiles` (with `id` in the body), `DELETE /api/v1/profiles/{name}` | create / update / delete |
| `GET /api/v1/profile/{name}?<params>` | **execute** the profile → rows |
| `GET /api/v1/profile/{name}?format=csv&scope=page` | export the current page |
| `GET /api/v1/profile/{name}?format=ndjson&scope=all` | stream every SQL/OpenSearch row |
| `GET /api/v1/profile/{name}/traces[/{traceId}]` | search or open the traces of an `opentelemetry` profile |
| `GET /api/v1/profile/{name}` + `Accept: application/schema+json` | per-profile schema: `properties` = FilterBar inputs, `x-clicky-columns` = DataTable columns |
| `GET /api/v1/profile/{name}?<params>` + `Accept: application/info+json` | **explain** the same execution → the provider query, its bound arguments, timings and paging headers, instead of rows |

(`?__schema` and `?__info` are accepted as aliases for their Accept headers.)

An info request runs the page it is asked about — that is the only way to know
what the provider was actually sent, since the query is rendered from the params
and filters in the URL. It never runs an all-row export: the scope is forced back
to one page, so explaining a download costs a page and not the download. A failed
execution answers with the same diagnostics plus the error, which is the case the
endpoint mostly exists for. It is what the result table's **Show query** menu item
reads.

Profile results export as JSON, NDJSON, CSV, YAML, Markdown, HTML, XLSX, or
PDF. SQL and OpenSearch all-row exports keep bounded memory by consuming a
backend cursor directly when every processor supports pages; whole-result
processors and top/global sorting use the buffered compatibility path. PDF is
capped at 1,000 rows. Schema-less all-row results can use JSON, NDJSON, or YAML;
table-oriented formats require declared columns.

Every execution path uses the same row pipeline:

```
provider rows → processors → aliases → ignore → row filters → columns → styles
```

Processors therefore read provider-native fields, while columns and aliases may
read fields produced by processors. Sampling skips processors unless processor
preview is enabled; the preview records the raw input and each raw processor
stage before mapping its final rows.

A trace streams page-capable processors one row at a time. A processor that
needs a whole result requires a bounded raw-row batch under `trace.buffer`:

```yaml
trace:
  buffer:
    maxRows: 200
    maxWait: 250ms
```

At least one bound is required and the first reached flushes the batch. A group
cannot cross a flush boundary. The remaining batch flushes when the provider
ends, the session is stopped, or its deadline is reached; `maxEvents` caps the
final emitted event ring rather than the raw input buffer.

## SQL Server XEvents

SQL Server connections have a **Trace** tab beside the browser. Opening either
tab never starts capture. Choose filters and click **Start**, then **Stop** to
finish capture and keep the results visible. Switching tabs preserves the
session; leaving the connection requests cleanup. The default capture limit is
five minutes, bounded by the server's session limits.

Start a connection capture with `POST /api/v1/connection/{id}/trace/sessions`
and a JSON body such as `{"duration":"5m","minDuration":"100ms"}`. It uses the existing
`/api/v1/sessions/{id}` status/stop and `/events` endpoints.

A capture is recorded in the server's trace store, so it stays readable after it ends and after a restart, until the store's retention removes it. The Live activity page lists a connection's earlier traces and names the open one in its address (`?traceSession=<id>`), so the link can be shared. Opening it needs neither the SQL Server nor its credentials. "Open in editor" puts a captured statement in the query editor without running it. A server without a trace store answers 503.

Saved trace-profile authoring and OIPA profile migration are separate
features, not part of this connection playground.

`POST /api/v1/connection/{id}/browser/explain` estimates a statement's execution plan without running it. The body is `{"sql":"SELECT 1","database":"warehouse"}`, where the database is optional. `sql` must be one query or `INSERT`, `UPDATE`, `DELETE` or `MERGE` statement; scripts, procedure calls and session commands are refused. The response has the ShowPlan XML in `plan` and the operator tree in `parsed`. The login needs the SHOWPLAN permission.

The provider (`tracing/sqlserver/xeprovider`) uses `tracing/sqlserver/xetrace`, migrated from OIPA's capture implementation.
It captures statement, RPC, batch-completion, and error events by default;
`sp_statement_completed` is opt-in via `events`. Database/user/application/host
patterns support `*` and `!` exclusions; with no database the capture scopes to
the connection's own, and `*` captures the whole instance.
Duration and CPU values in recorded events are milliseconds (`durationMs`, `cpuMs`). Permission failures
report the required grants without applying them. Stop drains pending events
and drops the server session before the query session becomes terminal; cleanup
errors remain visible. This is server-scoped XEvents, not Azure SQL Database's
database-scoped sessions.

## Embedding a trace store (`traceserve`)

`traceserve` serves the API of one trace results store — its profile API, the
sessions API and the profile OpenAPI document — from inside another program,
with no database. It serves no UI and does not link the explorer app
(`cmd/query/www`), so a library host builds without the app's `dist/`. Hosts
render the store with clicky-ui or `@flanksource/commons-db-ui` (whose
`OperationCatalog` reads `/api/openapi.json`). gavel mounts each test run's
store this way at `/query/<run id>`.

A store a closed host left behind, such as a finished run's, is served
read-only in one call:

```go
handler, closeStore, err := traceserve.Reopen(traceserve.ReopenOptions{Dir: storeDir, Kinds: kinds})
if errors.Is(err, os.ErrNotExist) {
	// the store is gone (pruned); Reopen creates nothing
}
defer closeStore()
mux.Handle("/query/", http.StripPrefix("/query", handler))
```

A host that captures into a store opens it, serves the runtime, and closes it
when done:

```go
runtime, closeStore, err := traceserve.Open(traceserve.OpenOptions{
	Dir: storeDir, Kinds: kinds, Retention: 7 * 24 * time.Hour,
})
defer closeStore()
handler, err := traceserve.Handler(traceserve.Options{Runtime: runtime, Authorize: traceserve.ReadOnly})
```

`Open` opens (or creates) the SQLite-backed store in `Dir` and returns the
`tracing.Runtime` that starts captures into it. `Reopen` refuses a `Dir` that
is missing (`os.ErrNotExist`) or not a directory, and serves with
`traceserve.ReadOnly`. `Handler` serves, relative to where it is mounted, and
answers `404` for every other path:

| Route | Purpose |
| --- | --- |
| `GET /api/v1/profile/traces%2F{kind}` | A window of a stream (`stream`, `afterSeq`, `toSeq`) |
| `GET /api/v1/traces/{kind}/export` | The window downloaded (`format`: `ndjson`, and the kind's own, such as `har` or `cast`) |
| `POST /api/v1/sessions/{id}/checkpoint` | Commit a running capture's reading now, with the kind's checkpoint params as an optional JSON body, such as `stacks`' `{"key", "pid", "transport", "reason", "dump"}` or `process_samples`' `{"key"}` (`409` when the session has no running capture, `400` for params its kind refuses or does not read) |
| `/api/v1/sessions...` | The sessions API over the store's captures |
| `GET /api/openapi.json` | The result profiles and session routes |

The checkpoint is `sessions.ActionCheckpoint`: a caller allowed to read a
session but not to checkpoint it is answered `403`. `traceserve.ReadOnly`
allows reads and checkpoints and refuses `ActionControl` (start, stop, extend,
restart); a nil `Authorize` allows everything.

### Serving the explorer app over a store

The explorer app is `www.Handler()`. `query serve` mounts it at `/`. A host that wants the app over an embedded store composes it under the same mount as the store's API, sending `/api/` to `traceserve.Handler` and everything else to `www.Handler()`. Release tags carry an embedded bundle. Local builds cache their pinned bundle in the configured pnpm store. Set `QUERY_ASSETS_DIR` to explicitly serve a different bundle.

The app adds `GET /traces/{kind}`, which redirects to its page for a window, keeping `stream`/`afterSeq`/`toSeq`. That link lives with the app because it names the app's pages.

The app works under any mount path: the served `index.html` carries
`<base href>` set to the path it was reached under, and the app prefixes its
API calls and routes with that path (`www/src/mount.ts`).

## Reusable connection stores

`query connections list/add/edit/validate/delete` manages file-backed connections by default, creating new connections in the shared global directory and editing existing files in their owning layer. Use `--source=db` to manage database records instead, and `-i` for Clicky's interactive forms. See the [connection CLI guide](connections/cli/README.md) for flags, examples, validation behavior, and layer precedence.

Standalone hosts can reuse `connection/store` without Mission Control or a database. `store.Open(app)` loads `$XDG_CONFIG_HOME/flanksource/connections`, `$XDG_CONFIG_HOME/<app>/connections`, then `./.connections`; when `XDG_CONFIG_HOME` is unset, the first two paths start at `~/.config`. Later layers replace earlier connections with the same namespace/name. Attach the store to the execution context to resolve files before an existing resolver and the database.

See the [commons-db connection documentation](../../README.md#reusable-connections) for typed YAML syntax, bare-name and `connection://` references, lookup precedence, credential sources, and the generic `WithConnectionResolver` API for application-owned configuration. `connections.NewStoreProvider` exposes this store through connection CRUD with an explicit writable layer. This is an embedding option; `query serve` uses the database-backed connection lifecycle described above.

## Architecture

`cmd/query` is an independent Go module. Its reusable code is split by domain:

- `connections` owns connection CRUD, discovery, actions, and browser/catalog APIs.
- `profiles` owns file/database stores, profile CRUD, execution, sampling, and OpenAPI.
- `sessions` owns trace/top execution plus live and persisted session APIs.
- `internal/app` composes those packages into the server runtime.
- `internal/commands` translates Cobra inputs into one application/library call per command.

Record streams and the result types served over them come from the
`github.com/flanksource/commons-db/recordstore` module. Releases tag the parent
module first and then publish the matching `recordstore/vX.Y.Z` and
`cmd/query/vX.Y.Z` nested-module tags. `replace` directives in `go.mod` resolve
the parent and `recordstore` modules from this checkout.

The server request pipeline (outer → inner) is:

```
sessions → profiles → connections → secrets → schemas → clicky executor + UI mux
```

- All connection/profile **CRUD** (list/get/create/update/delete), OpenAPI and the
  cobra CLI come from registered **clicky entities**. Create/Update use the
  context-aware handlers and read the raw nested JSON body via
  `rpc.RequestFromContext`, so connection `properties` and profile
  `provider`/`params`/`columns` survive intact (the executor still flattens flags
  for parameter-style operations).
- The application runtime registers `connection`, `profiles`, and each
  `profile-<slug>` before Cobra parses commands. `serve` injects the database,
  execution context, and database-backed profile store explicitly. The base
  profile flow needs no database — only postgres/sqlite processors do.
- Schemas are generated by `query/schema` and committed under `schemas/`
  (`task query:schema` / `query schema --out schemas`). `schemas/src/` contains
  the external-ref source graph: one component per connection type and query
  provider plus aggregate documents that reference those components. The
  top-level `connection.json` and `profile.json` bundle the same graph under
  local `$defs`, which is the self-contained shape clicky-ui's `JsonSchemaForm`
  consumes and the server returns via content negotiation.
- Query profiles may set `namespace`; it scopes secret/configmap references and
  workload URLs used by inline provider URLs. Saved connections continue to use
  their own namespace.

## Frontend (`www/`)

Runtime state defaults to `$XDG_CONFIG_HOME/flanksource/query`, falling back to
`~/.config/flanksource/query` on every operating system. Embedded PostgreSQL
uses the `postgres/` subdirectory and standalone/imported query profiles use
`profiles/`. Override
the root with `--config-dir` or `QUERY_CONFIG_DIR`; the existing
`--data-dir`/`QUERY_DATA_DIR` and `--profiles-dir`/`QUERY_PROFILES_DIR`
overrides remain available. Existing `.query/pg` and `./profiles` directories
are not migrated automatically.

`--db`/`QUERY_DB_URL` picks the store for `serve` and every sub-command alike:

| Value | Store |
| --- | --- |
| `embedded` (default) | profiles in `--profiles-dir`; everything else in the cluster under `--data-dir`, started or reused |
| a PostgreSQL DSN | that database, profiles included, migrated on connect |
| empty (`--db=`) | no database — YAML profiles, and `query connection` errors |

Connecting is deferred until a command needs the store, so `--help`, `version`,
`schema` and shell completion never start PostgreSQL. A cluster started by a
sub-command is left running for the next invocation; `serve` stops the one it
starts.

The toolbar exposes explicit **Add Connection** and **New Profile** actions; **New from Form** opens the whole profile schema instead of the guided builder.
Connections are persisted in the embedded database and profiles in `--profiles-dir`. Profiles an older version kept in the embedded database are moved to `profiles/` in the config directory the first time it is opened; one that differs from a file of the same name stays in the database and is logged. After
a profile is added, the UI refreshes its OpenAPI
discovery data and exposes the profile as a runnable sidebar surface without a
server restart.

A Vite + React app using `@flanksource/clicky-ui`'s `EntityExplorerApp`. Local Go builds and tests compile independently of `www/dist`. Vite serves the checkout directly in dev mode. The static handler serves a local or pinned bundle, including the matching JavaScript source maps.

```bash
task query:build         # build the Go binary
task query:dev           # serve the Go API and Vite from the checkout
task www:build           # build a static preview into www/dist
QUERY_ASSETS_DIR=cmd/query/www/dist ./.bin/query serve  # serve that preview from the repository root
```

`task www:build` reuses its existing output when the frontend inputs are unchanged. To serve a published bundle, set `QUERY_ASSETS_DIR` to the path printed by `make -s -C cmd/query ui-fetch UI_ASSET_REF=cmd/query/v<release>`. A checkout of a release containing the pin can omit `UI_ASSET_REF`. The first release with this workflow bootstraps the pin. The install is unpacked once on the pnpm store's volume, with its integrity pinned by the release. Set `QUERY_ASSETS_CACHE` to choose the cache directory explicitly. Fetching a private package requires registry credentials. [GitHub Packages authentication](https://docs.github.com/en/packages/working-with-a-github-packages-registry/working-with-the-npm-registry#authenticating-to-github-packages)

`make -C cmd/query install` and Gavel workspace builds call `make -s -C cmd/query ui-cache` to install the local bundle through pnpm and record its package pin in the binary. A cache hit skips Vite, including after `www/dist` is deleted. At startup deps discovers the active store from pnpm's user configuration. If you relocate the store, move its `deps-assets` directory with it for offline use. When the package is absent, the binary installs `@flanksource/commons-db-query-assets@latest` from GitHub Packages and reuses that verified version on subsequent launches. Configure GitHub Packages credentials for this cold fetch.

#### Reusing a build in release CI

`.github/scripts/query-assets.mjs` hashes the query frontend files, dependency pins, and build toolchain before invoking Vite. CI looks up the resulting private npm package version. A verified hit skips the frontend build, and a miss publishes the resulting `dist`. CI stages the bundle and embed provider on the release-only commit so downstream Go builds from the tag remain self-contained. Backend-only changes reuse the same asset pin.

To repeat this pattern, declare the frontend build inputs, publish an immutable package per input fingerprint, and wire the pinned package path into the app's asset resolver. Remove unpacked cache installs after servers using those paths have stopped. `pnpm store prune` can reclaim shared files once they are unreferenced. Retain package versions pinned by supported releases.

> Note: the per-resource schema endpoints (`Accept: application/schema+json`) are
> the contract that drives the connection if/then form, the profile-setup form,
> and the per-profile FilterBar + DataTable. `EntityExplorerApp`'s add/edit modals
> fetch these (clicky-ui `SchemaActionForm`) and render `JsonSchemaForm`; submit
> sends the nested value to the entity's create/update route.
