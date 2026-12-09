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

## Publishing pull request checks

Use the `git.PullRequestCheckWriter` capability of a hosted provider. Pass the base repository, PR number, and the full head SHA your service evaluated. Choose the check kind explicitly. Each call returns the provider ID of the written check.

| Provider | Kind | How to publish an update |
| --- | --- | --- |
| GitHub | `PullRequestCheckRun` | Use the returned `ID` as `CheckRunID`. The connection needs a GitHub App token with Checks write permission. For private repositories, the token also needs either Pull requests read or Contents read permission to verify the PR head. |
| GitHub | `PullRequestCheckCommitStatus` | Reuse the SHA and `Status.Context`. The token needs Commit statuses write permission. For private repositories, a fine-grained token also needs either Pull requests read or Contents read permission to verify the PR head. |
| Azure DevOps | `PullRequestCheckAzureStatus` | Reuse `Status.Context` and the evaluated SHA. The connection needs Code status write access (`vso.code_status`). Supplying `HeadSHA` also requires Code read access (`vso.code`) to list PR iterations. The last slash in the context separates the genre from the name. |
| GitLab | `PullRequestCheckCommitStatus` | Reuse the SHA, `Status.Context`, and `PipelineID` when supplied. The API token needs permission to post commit statuses in the source project. Pass a pipeline ID when several pipelines share a SHA. Retry the same request on a concurrent-update `409`. |
| GitLab | `PullRequestCheckExternalStatus` | Reuse the preconfigured project `ExternalCheckID` and evaluated SHA. This mode requires GitLab Ultimate and a token with permission to respond to the target project's check. Supply only `Status.State` in the status payload. A stale SHA returns `409`. |

For a revision-independent Azure check, omit `HeadSHA` to publish on the whole PR. This skips iteration retrieval, so Code status write access is sufficient. Supplying a SHA binds the result to the matching current iteration. Azure status policies can be configured to reset on new changes.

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
