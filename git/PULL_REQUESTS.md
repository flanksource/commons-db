# Pull request listing metadata

Use `Provider.ListPullRequests` to obtain PRs into a target branch. Apply application pagination before calling `ReadPullRequestMetadata` for the visible rows. Metadata reads use the existing provider connection and never start checks or modify a pull request.

```go
pulls, err := provider.ListPullRequests(ctx, repository, git.ListPullRequestsOptions{
    Base: "release/qa",
    State: git.PullRequestOpen,
    Limit: 6,
})
if err != nil {
    return err
}
for _, pull := range pulls[:min(5, len(pulls))] {
    metadata, err := git.ReadPullRequestMetadata(ctx, provider, repository, git.PullRequestMetadataOptions{
        Number: pull.Number,
        BaseSHA: targetSHA,
    })
    if err != nil {
        return err
    }
    render(pull, metadata)
}
```

`ctx` bounds upstream reads. `provider` is the authenticated repository provider. `repository` is its parsed `RepoURL`. `Number` selects a positive PR number. `BaseSHA` supplies the target branch revision resolved by the caller; when omitted, metadata preserves the revision reported by the provider.

Metadata includes the author and avatar, source and target revisions, provider-built branch/commit URLs, draft state, mergeability, the provider's merge reason and named check outcomes. GitHub combines commit statuses and check runs. Azure includes PR statuses and policy evaluations. GitLab reads commit statuses from the merge request's source project and reports the detailed merge status. Source links use the fork repository when present. A deleted source repository has no fabricated link.

Mergeability and check success are separate signals. `mergeable` means a merge has no reported conflicts; it does not certify that every approval or required check has passed. Unknown or pending provider state remains unknown or checking. Check retrieval failures return the readable metadata together with an error, allowing callers to retain revision links while explicitly reporting unavailable check data.

`RepoURL.RefWebURL` builds an upstream link for `WebRefOptions`. `Ref` names the branch or commit, `Kind` is `RefBranch` or `RefSHA`, and optional `Repository` selects a different repository path for a fork.

Run the provider fixture tests with:

```bash
go test ./git -ginkgo.focus='pull request listing metadata' -ginkgo.no-color
```

## Pull request collection

`git/pullrequests` keeps the pull requests of every repository it reads as a clicky L0 collection (`Prewarm{All}`), so a listing is answered from memory instead of a provider call. A scope is one repository: the caller names it and resolves it with `Options.Open` to a `*git.Repository` whose hosted `Provider` reads pull requests. A plain git remote is refused with `git.ErrPullRequestsUnsupported`.

```go
prs, err := pullrequests.New(ctx, pullrequests.Options{
    Store: l2, // the cache.ChangeStore rows and tracking state live in
    Open: func(ctx context.Context, scope string) (*git.Repository, error) {
        return openRepository(ctx, scope)
    },
    OnError: func(err error) { logger.Errorf("pull requests: %v", err) },
})
if err != nil {
    return err
}
defer prs.Close(ctx)
page, err := prs.Scope("acme/rules").List(ctx, pullrequests.ListOptions{Base: "release/qa", State: git.PullRequestOpen, Limit: 20})
```

`Scope(scope)` is the scope's `Reader`:
- `List` pages it newest first.
- `Get(ctx, number)` returns the held row, or reads an unheld pull request from the provider once and keeps it from then on. A pull request the provider doesn't know is `collection.ErrNotFound`.
- `Track` compares refs now.

Each row also carries `Fork`: the head lives outside the repository, judged by the provider's own name for it, or the provider no longer knows the head repository.

`Client(ctx, scope)` is the `Reader` plus the provider calls a cache cannot serve. They act on one pull request:
- `Read` is an authoritative read that also refreshes L0, for decisions on the current head.
- `Activity`, `Review`, `Labels`, `Checks` and `Metadata` read from the provider.
- `SetStatus` and `Comment` write to the provider.

A capability the provider lacks is an error, except review state outside Azure DevOps, which reads as none.

`git/pullrequests/pullrequeststest` gives specs a collection and client over a local bare remote and an in-memory provider (`pullrequeststest.New(GinkgoT(), pullrequeststest.Options{})`). The provider records lists, gets, checks, statuses and comments, and a spec scripts the refs with `Commit`, `SetRef` and `DropRef`.

The first read of a scope in any process lists every open pull request. It also lists up to `History` (default 50) closed and up to `History` merged pull requests closed within `HistoryWindow` (default 7 days). Later processes warm the rows from L2 without listing again.

`ListPullRequestsOptions.ClosedSince` drives that window, and callers can use it too. It is valid only for closed or merged pull requests and keeps those whose `PullRequest.ClosedAt` is at or after it. Each provider lists newest change first and stops paging at the first pull request changed before it, rather than reading the whole history. GitHub uses `sort=updated`. GitLab uses `updated_after` with `order_by=updated_at`. Azure DevOps uses `searchCriteria.minTime` with `queryTimeRangeType=closed`.

Changes are tracked from the pull request refs the remote advertises (`RemoteRefs.PullRequests`): GitHub `refs/pull/<n>/head` and `refs/pull/<n>/merge`, Azure DevOps `refs/pull/<n>/merge`, GitLab `refs/merge-requests/<n>/head`. Every `Interval` (default 1m), and whenever a caller calls `Track`, one ls-remote is compared with the ref signature each row was read at. Only these pull requests are re-read from the provider:

- a held pull request whose head or merge ref moved, appeared or vanished. GitHub drops the merge ref when a pull request closes, merges or conflicts, and a push to the base recomputes it.
- an unheld pull request numbered above the scope's high-water mark, which is a new one. Older unheld refs are history the scope does not keep: GitHub advertises a head ref for every pull request ever opened.
- every open pull request once `OpenRefresh` (default 15m) has passed. Refs cannot show a title, label or reviewer change, nor a GitLab merge, which keeps the head ref.

More than five re-reads are served by one list of the open pull requests. A pull request the provider answers 404 for is dropped. Unchanged rows are not rewritten, so listeners hear only real changes. Rows outlive their last write in L2 by 30 days.

### With webhooks

A collection that is told of changes needs to poll only for what was missed:

- `Apply(ctx, scope, pull)` stores a pull request as a webhook showed it, unless the held row is newer. It makes no provider call.
- `Invalidate(ctx, scope, number)` reads one pull request from the provider again, and removes it if it is gone.
- `Options.Live` says whether a scope is being told of its changes. While it is, the scope is tracked every `LiveInterval` (default 15m) instead of every `Interval`.

`Apply` and `Invalidate` ignore a scope nothing has read yet, because its first read lists the pull requests. [`githubevents`](README.md#github-app-l0-caches) can drive all three: `ProjectorOptions.PullRequest` calls `Apply`, and `Projector.Live` answers `Live`.

## Publishing pull request checks

Use the `git.PullRequestCheckWriter` capability of a hosted provider. Pass the base repository, PR number, and the full head SHA your service evaluated. Choose the check kind explicitly. Each call returns the provider ID of the written check.

| Provider | Kind | How to publish an update |
| --- | --- | --- |
| GitHub | `PullRequestCheckRun` | Use the returned `ID` as `CheckRunID`. The connection needs a GitHub App token with Checks write permission, plus Pull requests read or Contents read to look up the pull request. |
| GitHub | `PullRequestCheckCommitStatus` | Reuse the SHA and `Status.Context`. The token needs Commit statuses write permission, plus Pull requests read or Contents read to look up the pull request. |
| Azure DevOps | `PullRequestCheckAzureStatus` | Reuse `Status.Context` and the evaluated SHA. The connection needs Code status write access; a non-empty `HeadSHA` also needs Code read (`vso.code`) to list the pull request iterations. The last slash in the context separates the genre from the name. |
| GitLab | `PullRequestCheckCommitStatus` | Reuse the SHA, `Status.Context`, and `PipelineID` when supplied. The API token needs permission to post commit statuses in the source project. Pass a pipeline ID when several pipelines share a SHA. Retry the same request on a concurrent-update `409`. |
| GitLab | `PullRequestCheckExternalStatus` | Reuse the preconfigured project `ExternalCheckID` and evaluated SHA. This mode requires GitLab Ultimate and a token with permission to respond to the target project's check. Supply only `Status.State` in the status payload. A stale SHA returns `409`. |

For a revision-independent Azure check, omit `HeadSHA` to publish on the whole PR. Supplying a SHA binds the result to the matching current iteration. Azure status policies can be configured to reset on new changes.

Create a pending GitHub Check Run and save its ID to report the final result:

```go
writer, ok := provider.(git.PullRequestCheckWriter)
if !ok {
    return fmt.Errorf("provider %s cannot write pull request checks", provider.Type())
}
options := git.PullRequestCheckOptions{
    Number: pull.Number,
    Kind: git.PullRequestCheckRun,
    HeadSHA: evaluatedSHA,
    Status: git.CommitStatus{
        Context: "ci/integration",
        State: git.CommitStatePending,
        Description: "Integration tests queued",
        TargetURL: runURL,
    },
}
run, err := writer.SetPullRequestCheck(ctx, repository, options)
if err != nil {
    return err
}

// After the integration tests succeed, update this run.
options.CheckRunID = run.ID
options.Status.State = git.CommitStateSuccess
options.Status.Description = "Integration tests passed"
_, err = writer.SetPullRequestCheck(ctx, repository, options)
return err
```

For the GitLab external-check widget, publish the outcome using the ID from the project's status check settings:

```go
_, err := writer.SetPullRequestCheck(ctx, repository, git.PullRequestCheckOptions{
    Number: pull.Number,
    Kind: git.PullRequestCheckExternalStatus,
    HeadSHA: evaluatedSHA,
    ExternalCheckID: configuredCheckID,
    Status: git.CommitStatus{State: git.CommitStateSuccess},
})
return err
```
