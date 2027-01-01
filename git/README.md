# Git

Read and write repositories on GitHub, GitLab, Azure DevOps and plain Git remotes, and cache what was read.

| To | See |
| --- | --- |
| cache fetched objects, and check out or clone from them | [Repository caches](#repository-caches) |
| compare, read history and read files at a commit | [READS.md](READS.md) |
| list connections, repositories, refs, files and pipelines for a UI | [browse](browse/README.md) |
| list pull requests from memory, and publish checks on them | [PULL_REQUESTS.md](PULL_REQUESTS.md) |
| keep an account's repositories, branches, pull requests and checks in L0, driven by a GitHub App's webhooks | [GitHub App L0 caches](#github-app-l0-caches) |
| store comments in Git | [comments](comments/README.md) |
| prepare sources from a local checkout | [SOURCES.md](SOURCES.md) |
| cache provider and Git lookups | [readcache](readcache/README.md) |
| report Git time to a browser | [SERVER_TIMING.md](SERVER_TIMING.md) |

## Repository caches

`Cache{Root: ...}` stores fetched Git objects and leases working trees. Each repository has its own bare mirror and worktrees under `Root/v2/<repository-key>`. Complete GitHub and Azure DevOps mirrors automatically use a ref-bearing alternate for their organization. Git negotiates reuse directly with the remote. Local repositories and other Git providers use per-repository mirrors.

```go
cache := &git.Cache{Root: cacheDirectory}
worktree, err := cache.Checkout(ctx, repository, git.CheckoutOptions{
    Ref: "main", Ephemeral: true,
})
if err != nil {
    return err
}
defer worktree.Release()
```

The pool key comes from the provider instance and organization in the clone URL. GitHub uses the owner namespace. Azure DevOps Services recognizes its HTTPS and SSH aliases and shares across projects in the same organization. Azure DevOps Server uses the server and collection. Repositories in an organization share objects across connection credentials. Git uses the requested repository's credentials for network requests.

The cache accepts a known SHA from the repository mirror or its organization pool. The pool retains the commits of each repository by its key, with a stamp of when a cache last used it. Maintenance removes the refs of repositories unused for `PoolRetain` before collecting unreferenced objects. `Evict` operates on one repository key and refuses a mirror with a leased worktree.

## Shared object pools

By default the pools live under `Root/v2/pools`, locked with `flock` files there. To share them between hosts, for example on a ReadWriteMany volume, set `PoolRoot` to the pool volume and `Locker` to a `lease.Locker` with scope `git-pool` that every sharing host reaches:

```go
locks, err := leaseredis.New(valkeyClient, lease.ExpiringOptions{Options: lease.Options{Scope: "git-pool"}})
if err != nil {
    return err
}
cache := &git.Cache{Root: localDisk, PoolRoot: "/mnt/git-pool", Locker: locks, PoolRetain: 30 * 24 * time.Hour}
```

- A cache with `PoolRoot` and no `Locker` fails at its first pool use with `shared git pool <path> requires Cache.Locker`. It never falls back to `flock`, which cannot detect a dead holder across hosts.
- Every host mounts the pool at the same path. Mirrors name it in an absolute alternate, and a mirror whose alternate points at a different pool is refused, naming both paths.
- Mirrors and worktrees stay local to each cache's `Root`, under `flock`.
- `Holder` names this process in lease reports. It defaults to `POD_NAME`, else `<hostname>-<pid>`.
- Pool maintenance prunes a repository only once no cache has pinned, fetched or reconciled it for `PoolRetain` (30 days by default). Every cache that shares a pool must run `Maintain` more often than that, because its reconcile step is what keeps the repositories its idle mirrors borrow from.

See [READS.md](READS.md#shared-pools) for the lease and retention details.

## Independent clones

Pass the same cache to `CloneOptions` to fetch once into the cache and copy the requested history locally:

```go
_, err := git.Clone(ctx, repository, git.CloneOptions{
    Dir: destination, Ref: "main", Cache: cache,
})
if err != nil {
    return err
}
```

The destination has its own objects, its `origin` names the requested repository, and it remains usable after the cache is removed. No persistent alternates are installed. Omitting `Cache` uses the ordinary remote clone path.

`Depth` limits standalone clone history. The cache itself holds complete histories only, stored once in the organization pool; see [READS.md](READS.md#complete-histories-stored-once). Fetch progress reports the pool key and transferred bytes when available.

## GitHub App L0 caches

`githubevents` keeps the repositories, branches, pull requests and checks of every account a GitHub App is installed in, in L0 on every node. The App's webhooks drive it, so reads come from memory and GitHub is not polled for each one.

Set the App up with:

- a webhook that posts `application/json` to the handler, with a secret;
- the events `push`, `pull_request`, `pull_request_review`, `check_run`, `check_suite`, `workflow_run`, `status`, `repository` and `organization`. GitHub sends an App `installation` and `installation_repositories` without asking;
- read access to what those events need: metadata, contents, pull requests, checks, commit statuses, actions and organization members. An event you leave out only leaves its rows out.

```go
// Each node that receives webhooks:
handler, err := githubevents.NewHandler(githubevents.HandlerOptions{Verifier: verifier, Log: log})

// Every node:
caches, err := githubevents.OpenCaches(ctx, githubevents.CacheOptions{Database: database, OnError: onError})
projector, err := githubevents.NewProjector(githubevents.ProjectorOptions{Feed: feed, Caches: caches, Reconciler: reconciler})
go projector.Run(ctx)

page, err := caches.PullRequests.Query(ctx, collection.Query[githubevents.Row[git.PullRequest]]{
    Scopes: []string{githubevents.Stream("github.com", ownerID)}, Filters: map[string][]string{"state": {"open"}},
})
```

- **`Handler`** checks the signature and answers 202 once the event is in the log, or 503 when it could not be stored.
- **`Log` and `Feed`** are interfaces. `recordstore/githublog` implements them over a log replicated to object storage.
- **`Projector`** folds the events into the caches. Every node comes to the same rows, also when events arrive late, twice or out of order.
- **`Caches`** keeps its rows in SQLite tables when given a `Database`, so a restarted process serves them at once. The caches check no access: authorize every read.

One elected node also runs these:

- **`Refresher`** finds what no event told of, such as repositories from before the webhook was set up. It reads recently active repositories every 15 minutes and the others once a day. Merged and closed pull requests, finished checks, and archived repositories it has read once are never read again.
- **`Reconciler`** reads what a webhook leaves open, such as whether a pull request can be merged.
- **`Redelivery`** asks GitHub to send failed webhooks again. It needs a GitHub App connection (`git.NewGitHubDeliveries`).

What they read from the API goes through the log too, so one read serves every node. Checks are not read from the API: one whose last webhook was lost stays unfinished.

[`cmd/gitwatch`](../cmd/gitwatch/README.md) is a live view of an organization built on these.

See the [GitHub events guide](../docs/src/content/docs/recordstore/github-events.mdx) for the setup, compaction and retention. To poll less with `git/pullrequests`, see [PULL_REQUESTS.md](PULL_REQUESTS.md#with-webhooks).
