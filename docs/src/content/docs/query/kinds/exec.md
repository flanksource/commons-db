---
title: exec
description: The exec kind — run a command without a shell and read its JSON or NDJSON output as rows. Disabled until the host opts in.
sidebar:
  label: exec
  order: 20
---

The `exec` kind runs a command and turns its JSON standard output into rows. The command runs without a shell, so a templated argument cannot inject another command. Because the kind executes whatever command a profile names, it is opt-in, and it refuses to run until the host enables it.

## Connection

Optional, and the `query` is not used. The profile names the command in its options. An `aws` connection's credentials are written for the AWS CLI and SDKs. With `options.connectionEnv`, the username and password of any connection are set in the variables it names. Any other connection is refused.

## Enabling it

The kind is registered with every host through `query/providers`, but every call fails with `the exec query provider runs commands and is disabled on this host: set -P query.exec.enabled=true to opt in` until the host opts in:

- Set the property `query.exec.enabled=true`, for example `-P query.exec.enabled=true` on the `query` command.
- Or call `exec.Enable()` from `query/providers/exec`, for a host that trusts every profile it runs, such as a CLI or a fixture runner. An explicit `query.exec.enabled=false` still wins.

A server that accepts inline profiles should enable it only when it trusts every caller that can post one.

## Spec fields

| Field | YAML key | Meaning |
| --- | --- | --- |
| Command | `options.command` | Required. The executable, resolved on `PATH`. Never run through a shell |
| Args | `options.args` | The arguments, passed as argv |
| Env | `options.env` | Variables set for the command |
| Connection env | `options.connectionEnv` | `username` and `password`: the variables the connection's credentials are set in |
| Passthrough env | `options.passthroughEnv` | Names of host variables handed to the command. The rest of the host environment is withheld |
| Dir | `options.dir` | The working directory. Empty runs in a fresh temporary directory that is removed afterwards |
| Format | `options.format` | How stdout is read: `json` (exactly one value), `ndjson` (one object per line) or `auto` (one or more values, the default). Any other value is refused |
| JSONPath | `options.jsonpath` | Extracts an inner array or object from each value, for example `$.items` |
| Timeout | `options.timeout` | A Go duration after which the command is killed. It must be positive. Empty waits for the command or the request's own deadline |

Parameters are templated into every option string, so `args` can carry them.

## Capabilities

| Capability | Support |
| --- | --- |
| Column filters | No |
| Requested sort | No |
| Paging | Offset. With `format: ndjson` the kind pages natively, decoding lines as the command writes them. Other formats read the whole output |
| Live tail | No |

## Example

```yaml
profile: Namespaces
provider:
  type: exec
  options:
    command: kubectl
    args: [get, namespaces, -o, json]
    format: json
    jsonpath: $.items
    timeout: 30s
columns:
  - name: name
    cel: row.metadata.name
  - name: created
    type: datetime
    cel: row.metadata.creationTimestamp
```

## Rows

Each JSON value is read, `jsonpath` is applied to it, and the result becomes rows the same way as for [`http`](/query/kinds/http/): an array of objects gives one row each, and an object gives one row. With `json`, a command that prints other than one value fails with `format json wants exactly one json value`. With `ndjson`, each line is one object.

## Limits and gotchas

- A non-zero exit code fails with the exit code and up to the last 2,048 bytes of standard error. Output on standard error is redacted before it is forwarded to the host.
- The shell runner redacts any value that matches an `env` or `passthroughEnv` value. If the redaction marker `[REDACTED]` appears in standard output of a profile that sets either, the read fails, because the row data would be corrupted.
- A fresh temporary directory is the default working directory. Set `dir` for a command that reads relative paths.
- The read of a non-NDJSON format is buffered. Prefer `ndjson` for a large output that should page.
- The command runs with the privileges of the host process. Enable the kind only for profiles you trust.
