# Git comment storage

The module owns its Go types and [JSON Schema](records.schema.json). The same schema is available as `comments.Schema`. Hosts supply Git credentials, an authenticated principal, authorization, target resolution and workflow rules.

```go
import (
    "github.com/flanksource/commons-db/git"
    "github.com/flanksource/commons-db/git/comments"
)

func open(cache *git.Cache, repo *git.Repository) (*comments.Store, error) {
    return comments.New(comments.Options{
        Cache: cache, Repository: repo, Branch: "review/comments",
    })
}
```

Use `Create`, `Get`, `Mutate` and `Page` with the local Comment, Change, Principal and Filter types. A Transaction callback receives a scoped *Store. Use it for every operation in the batch, including attachment writes.

The first write creates an orphan branch. Existing branches must carry a supported manifest. Each transaction publishes a child of the observed tip. Concurrent changes to unrelated paths are retried up to three times with new event sequences. A competing change to the same path returns a conflict. Failed pushes return errors. For an ambiguous network failure, check remote state before retrying. Use the original request ID when retrying creation.

## Format version 1

The root manifest.json contains format git-comments, version 1 and tenants indexed by the SHA-256 digest of the tenant ID. Each tenant entry holds id and lastSequence. All remaining paths are relative to tenants/<tenant digest>/.

| File | Contents |
| --- | --- |
| `threads/<id>.json` | Complete Comment including its Target, replies and attachment metadata |
| `events/<12-digit sequence>.json` | Event, ordered across all scopes in this tenant |
| `requests/<SHA-256 of request ID>.json` | requestId, requestHash and commentId |
| `reads/<actor digest>/<id>.json` | ReadMarker for the actor's kind and ID, separated by a zero byte before hashing |
| `attachments/<id>` | Raw attachment bytes |

A thread can be retargeted within its original scope. Mutate rejects changes to the scope URI with ErrInvalid so historical events stay in the same collection. The target URI selects a resource. The supported facets are file, image and page. The host interprets selector JSON and source revisions. Use a target prefix to find domain-specific resources such as requirements.

Each blob operation outside a transaction publishes separately.

Git records the comment or reply author and puts the new text in the commit body. Edits and review actions use the acting reviewer. The name comes from the display label or actor ID. User IDs that are email addresses supply the Git email. Other identities use a stable address under `git.invalid` derived from the actor kind and ID. Agent sessions therefore show the model name without exposing the session ID in the email. A batch credits its first author and lists additional authors in Git co-author trailers. Resource writes without a comment event use the service identity.

## Inspection and recovery

```sh
git fetch origin refs/heads/review/comments:refs/remotes/origin/review/comments
git log --format=full FETCH_HEAD
git show FETCH_HEAD:manifest.json
git bundle create comments.bundle refs/remotes/origin/review/comments
```

Restore the bundle into a new bare repository and verify the manifest before switching writers.

```sh
git init --bare recovered.git
git -C recovered.git fetch ../comments.bundle refs/remotes/origin/review/comments:refs/heads/review/comments
git -C recovered.git show refs/heads/review/comments:manifest.json
```

Use a single authoritative remote. Never merge configuration branches into the comments branch.

## Cached reads

Create one process-wide `reads := comments.NewReadCache(time.Now)` and pass `Reads: reads, Namespace: tenant` in each request's options. Authorize every request before opening the store. Up to 32 branch projections are shared within a namespace, repository credential identity and branch. Omitting Reads checks Git on every read.

Clicky SWR keeps the branch tip fresh for five seconds. During the next minute a read returns the last snapshot and starts one background refresh with a 30-second timeout. Expired reads and transactions consult Git synchronously. A refresh walks the linear commit log and reads changed paths at the new tip. Rewritten history and missing branches cause errors. A successful write updates the shared projection immediately.

Anyone with Git read access can see retained history, including deleted content, attachments and read markers. Use a dedicated private repository for different access or retention requirements. Tenant paths only separate application queries.

Run `make test`, `make lint` and `make build` in this module. The tests use local disposable remotes.
