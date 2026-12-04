# Jira connections

A `jira` connection is a Jira Cloud or Data Center site and the credentials to call its REST API v3. It is created like any other connection (the Connections page, `connections add jira`, or a `Connection` resource) and used from Go through `connection.JiraConnection` and the `jira` client package.

## Fields

| Field | Meaning |
| --- | --- |
| `url` | The Jira site, `https://acme.atlassian.net`. A bare name (`acme`) becomes `https://acme.atlassian.net`. `http` is accepted only for `localhost`, `127.0.0.1` and `::1`. A path (a Data Center context path) is kept; a query, fragment or embedded credentials are refused. |
| `username`, `password` | Basic auth: the account email and an API token. |
| `bearer` | An OAuth access token. |
| `cloudID` | An Atlassian cloud id. Requests then go through `https://api.atlassian.com/ex/jira/<cloudID>`, which scoped API tokens and OAuth tokens need. |

Values accept the usual references (`secret://name/key`, `configmap://name/key`, ...).

## Two ways to authenticate

A connection carries exactly one credential shape, and creating a client with neither or both fails.

- **API token**: `username` (the email) and `password` (the token), with a `url`. The client sends `Authorization: Basic base64(email:token)`.
- **OAuth**: `bearer`, with the `url` optional. The client sends `Authorization: Bearer <token>` and asks `https://api.atlassian.com/oauth/token/accessible-resources` which sites the token reaches. With several, name one by `url` or `cloudID`; with none matching, the client refuses to start.

In a stored connection (`models.Connection`) the email is `username`, the token is `password`, and the OAuth token and cloud id are the `bearer` and `cloudID` properties, as `bearer` is for `http` connections. In a `Connection` resource:

```yaml
apiVersion: mission-control.flanksource.com/v1
kind: Connection
metadata: {name: tracker}
spec:
  jira:
    url: https://acme.atlassian.net
    username: {value: dev@example.com}
    password: {valueFrom: {secretKeyRef: {name: jira, key: token}}}
```

Another connection can point at it with `connection://tracker`: `JiraConnection{ConnectionName: "connection://tracker"}.Hydrate(ctx)` fills the fields the caller left empty from the stored connection and resolves every reference. A referenced connection of another type is refused. A caller that sets its own credentials keeps them; the stored credentials are not mixed in.

## Test

**Test** and **Validate** on the Connections page (and `connections validate`) call `GET /rest/api/3/myself` through the client, so a rejected credential, an unreachable site or an unavailable OAuth site fails the test; success reports the site and the account's display name. Error bodies are cut at 4096 bytes and the token, the basic-auth header value and the OAuth token are redacted.

## Client

```go
conn := connection.JiraConnection{ConnectionName: "connection://tracker"}
if err := conn.Hydrate(ctx); err != nil { ... }
client, err := jira.NewClient(ctx, conn) // validates, resolves the OAuth site
raw, err := client.GetIssue(ctx, jira.GetIssueOptions{Key: "ABC-1"})
page, err := client.SearchPage(ctx, jira.SearchOptions{JQL: "project = ABC ORDER BY key", Fields: []string{"summary"}, Limit: 100})
```

The client returns Jira's JSON as `json.RawMessage` and models nothing: no ADF, markdown or issue types. `Request` and `JSON` make any other `/rest/api/3` call with the same authentication and error handling. `jira.WithHTTPClient` supplies the `commons/http` client, for tests and for callers that attach their own logging or HAR capture; the client still sets a 45s timeout and refuses redirects.
