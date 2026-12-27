# fcurl

Run a sequence of requests from a YAML file or edit and run them in a local browser workspace. The sequence is Hurl-style. The input format is YAML with one [curl request](../../curl/README.md) per document. Native `.hurl` syntax, captures and assertions are outside the format.

## Try it locally

From the repository root, use the Go version in [go.mod](go.mod), Node 22 or later, pnpm 11 and curl 7.72 or later.

```sh
make -C cmd/fcurl build
.tmp/bin/fcurl serve
```

Open [the workspace](http://127.0.0.1:8080/) and choose Run all. The sample queries use the local server. The second waits five seconds so you can try Cancel. Use `--port 0` for an automatically assigned port and adjust the example base URL accordingly.

With the server running on port 8080, try these commands in a second terminal.

```sh
.tmp/bin/fcurl validate cmd/fcurl/examples/local.yaml --variables cmd/fcurl/examples/local-vars.yaml
.tmp/bin/fcurl cmd/fcurl/examples/local.yaml --variables cmd/fcurl/examples/local-vars.yaml --name "List projects" --raw
.tmp/bin/fcurl run cmd/fcurl/examples/local.yaml --var baseUrl=http://127.0.0.1:8080 --json
.tmp/bin/fcurl protocols --json
.tmp/bin/fcurl schema https
```

The build embeds the UI and disables CGO. The resulting executable needs curl on PATH at runtime. Use `--curl` to select another binary. Starting a process per transfer costs startup time and gives each request its own connection state. This avoids the native headers, linker dependencies and target-specific builds of Go bindings to libcurl. The installed curl determines available protocols and features. The CLI schema is for offline authoring and the UI filters its forms to the local installation.

## Request files

Use **Add examples** to append the [multi-protocol batch](examples/multi-protocol.yaml) to your current requests. It checks an HTTPS health endpoint, lists FTP files, requests IMAPS mailbox counts and looks up a word over DICT. Replace the reserved example hosts with your services before running. To check one example without contacting a server, run `.tmp/bin/fcurl validate cmd/fcurl/examples/multi-protocol.yaml --name "List FTP reports"`.

The protocol picker beside the URL lists schemes available to this workspace. Switching between HTTP and HTTPS keeps request options. Switching families prompts before clearing options. If the address starts with a variable such as `{{baseUrl}}`, switching uses an example address to avoid copying resolved variables into the source.

```yaml
name: List projects
url: "{{baseUrl}}/sample/projects"
method: GET
headers:
  Accept: application/json
timeout: 5s
---
name: Delayed response
disabled: true
url: "{{baseUrl}}/sample/slow"
```

- Separate documents with `---`. The URL scheme selects the protocol. Optional `name` labels the request and `disabled: true` skips it. YAML aliases are unsupported.
- Pass files in execution order. Use `-` or omit all filenames for stdin. Select a unique enabled request by `--name` or use `--index` counting from one across files, including disabled entries.
- Quote values beginning with `{{variable}}`. Substitution happens once in string values after YAML parsing. The CLI reads environment variables, then a YAML mapping from `--variables`, then repeatable `--var key=value` overrides. Missing variables fail validation.
- All selected requests are validated before the first transfer. They run sequentially. HTTP error statuses normally return responses. Transfer failures stop the batch unless `--continue-on-error` is set. The command still exits unsuccessfully if any transfer failed.
- Set the default per-request timeout with `--timeout` (30s). Buffered bodies are limited to 16 MiB per request. Use `--raw` for one streaming body, `--json` for a result array with base64 bodies, or `-v` for headers and timing. Use `-o path` to replace an output file. Input files are protected.

## Workspace and trust

Start `fcurl serve [file]` to preload a file or use Open in the workspace. Edit a document as YAML or switch to the generated form. Preview masks header values, omits the query string and shows the body size. Save downloads the edited YAML. Browser environment values stay in memory.

The server binds to IPv4 loopback. It uses explicit `--variables` and `--var` values plus browser overrides for substitution. It does not expose the shell environment as template variables. Only use trusted documents and local sessions. Requests can reach private services, send supplied secrets and modify remote data. Source text, responses, headers and diagnostics may contain secrets. Keep `--allow-local-files` and `--allow-credential-forwarding` off unless you trust the requests with filesystem access or credential forwarding on redirects.

See [the local API](openapi.yaml) for validation, preview and streaming. Closing the run stream cancels that batch.

## Development

Run `make -C cmd/fcurl build lint test` and `make -C curl test`. The Makefile creates an ignored workspace pointing at the sibling curl checkout before release. For UI development run `pnpm --dir cmd/fcurl/www dev` and `.tmp/bin/fcurl serve --dev` in separate terminals and open the fcurl URL.
