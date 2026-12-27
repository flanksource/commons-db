# Portable curl client

`github.com/flanksource/commons-db/curl` is a standalone Go module. It starts an installed curl process for each transfer. Importing the parent module does not pull it in. The runtime uses only the Go standard library and builds with CGO disabled.

## Setup

After the module is released, install it with `go get github.com/flanksource/commons-db/curl@latest`. For local development, run these commands from the repository root.

```sh
curl -q --version
make -C curl test
GOWORK=off go -C curl run ./examples/http
GOWORK=off go -C curl run ./examples/schema ftp
```

Use curl 7.72 or newer for JSON transfer statistics. The client looks for `curl` on PATH unless `Options.Executable` specifies another binary. On Windows provide the path to `curl.exe`. When provisioning a binary through `deps.Package`, define the target platform's package in the consuming application's registry, install it during deployment, and pass the installed executable path to the client. The library never installs software.

## Transfers

```go
client, err := curl.NewClient(curl.Options{
    Timeout: "10s",
    TLS: &curl.TLSOptions{TLSMax: curl.TLSMax13},
})
if err != nil {
    return err
}
res, err := client.HTTP(ctx, curl.HTTPRequest{
    URL: "https://example.com/",
    Method: curl.GET,
    Headers: map[string]string{"Accept": "application/json"},
})
if err != nil {
    return err
}
defer res.Body.Close()
if !res.IsOK() {
    return fmt.Errorf("HTTP %d", res.StatusCode)
}
return res.Into(&result)
```

The [HTTP example](examples/http/main.go) runs against a local server. Family methods accept both plain and secure schemes, so `client.FTP` accepts FTP and FTPS. The secure method `client.FTPS` accepts FTPS only. FTP's `Method` controls directory traversal and `FTPCommand` sets a custom command. For HTTP, `HEAD` selects curl's header-only behavior.

Request fields override corresponding client options. Pointer booleans and integers distinguish false and zero from omission. Durations use Go syntax such as `500ms` or `1m30s`. Repeated flags use slices. Use `Headers` for single header values and `Transfer.Header` for repeated header lines.

- `Body` sends literal data. `Upload` streams an `io.Reader` through curl's upload mode. Choose one input mode per request.
- `Output` streams to an `io.Writer` and leaves the response body empty. Otherwise `MaxBodyBytes` defaults to 16 MiB.
- `StatusCode`, `Headers`, `EffectiveURL`, byte counts and timings describe the transfer. HTTP error statuses are responses by default. Use `errors.As` with `*curl.ExitError` for curl process failures.
- `Diagnostics.Verbose` exposes HTTP status lines through `Response.Diagnostics`. Response headers, effective URLs, bodies and explicitly requested trace files can contain sensitive information.

## Clicky UI forms

Use `curl.Protocols()` and `curl.Schema(protocol)` for offline authoring. Use `client.Capabilities(ctx)` and `client.Schema(ctx, protocol)` for a particular installation. The latter filters by advertised protocols, flags, required features and local policy. Availability of SSH, HTTP/3, WebSockets and other optional features varies across builds. WebSockets and interactive protocols have the semantics of a single curl CLI invocation.

Pass the resulting schema to `JsonSchemaForm` as its `schema` prop. The value is a JSON or YAML representation of `curl.Request`. For example, this FTP value uses an enum, an explicit timeout and a retry count.

```json
{
  "url": "ftp://example.com/reports/",
  "method": "singlecwd",
  "timeout": "15s",
  "retry": {"retry": 2},
  "transfer": {"listOnly": true}
}
```

Use a strict decoder (for JSON, `Decoder.DisallowUnknownFields()`) and call `client.Do(ctx, request)`. The URL selects the protocol. Run the [schema example](examples/schema/main.go) with a scheme such as `ftp`, `https`, `sftp` or `smtp` to inspect labels, descriptions, defaults, enum help, password fields, layout and curl metadata.

## Trust boundary

The executable, local file access, credential forwarding, streams and buffer limits are controlled by Go callers. Keep `AllowLocalFiles` and `AllowCredentialForwarding` disabled for untrusted forms. Local files include certificates, upload paths, trace outputs and the FILE protocol. A client with local file access can read or overwrite files as the current OS user.

Requests can reach network services, select proxies, change TLS verification and perform writes. Apply destination, operation and credential policies before accepting remote users' requests. The schema is not a security sandbox. The runner disables curlrc and URL globbing, restricts redirects to HTTP and HTTPS and passes options through stdin or a private temporary config while stdin carries a body. It inherits the process environment, including proxy settings.

## Regeneration and verification

`make -C curl generate` imports the checksum-pinned curl 8.24.0 source. `make -C curl check` compares the catalog, Go types, protocol methods and license with the upstream archive. For offline checking from this directory use `GOWORK=off go run ./hack/generate -archive path/to/curl-8_24_0.tar.gz -check`. Ordinary builds and schema generation from the embedded catalog need no download.

The generator reads [option frontmatter and documentation](https://github.com/curl/curl/tree/curl-8_24_0/docs/cmdline-opts) and the libcurl protocol list. It adds CLI gateway schemes and older SMB and RTMP variants for compatibility. `Catalog()` includes all 278 documented switches. The 40 entries classified as process or execution controls are reserved for the runner or operate outside single transfers. See [COPYING.curl](COPYING.curl) for the upstream license.

Run `make -C curl lint build test` for the portable checks. On a build with SFTP support, run `GOWORK=off CGO_ENABLED=0 go -C curl test -tags curl_sftp ./...` to include the local SSH fixture. Set `CURL_SFTP_EXECUTABLE` to select a different binary for that fixture.
