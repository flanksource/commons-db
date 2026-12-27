package git

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/flanksource/commons-db/models"
)

// PullRequestCheckWriter publishes checks through the authenticated provider.
type PullRequestCheckWriter interface {
	SetPullRequestCheck(ctx context.Context, repo RepoURL, options PullRequestCheckOptions) (PullRequestCheckResult, error)
}

type PullRequestCheckKind string

const (
	PullRequestCheckCommitStatus   PullRequestCheckKind = "commit-status"
	PullRequestCheckRun            PullRequestCheckKind = "check-run"
	PullRequestCheckAzureStatus    PullRequestCheckKind = "pull-request-status"
	PullRequestCheckExternalStatus PullRequestCheckKind = "external-status-check"
)

type CheckAnnotation struct {
	Path      string `json:"path"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	Level     string `json:"annotation_level"`
	Message   string `json:"message"`
	Title     string `json:"title,omitempty"`
}

// CheckRunOptions targets a GitHub commit directly when Number is zero.
type CheckRunOptions struct {
	ExternalID  string
	InProgress  bool
	Cancelled   bool
	Title       string
	Annotations []CheckAnnotation
}

type PullRequestCheckOptions struct {
	Run    *CheckRunOptions
	Number int
	Kind   PullRequestCheckKind
	// HeadSHA is the full SHA that was evaluated. Azure accepts an empty SHA for PR-wide checks.
	HeadSHA string
	// Status names the check and describes its outcome. GitLab external checks use only State.
	Status CommitStatus
	// CheckRunID is the GitHub run to update. Zero creates a check run.
	CheckRunID int64
	// ExternalCheckID identifies a configured GitLab external status check.
	ExternalCheckID int64
	// PipelineID optionally selects the GitLab pipeline for a commit status.
	PipelineID int64
	// AllowSupersededHead lets an Azure check be written on the iteration of a
	// HeadSHA the pull request has moved past, which decides nothing about its current head.
	AllowSupersededHead bool
}

// PullRequestCheckResult identifies the written check. A GitLab external
// check returns its configured service ID.
type PullRequestCheckResult struct {
	ID int64
}

func (o PullRequestCheckOptions) validate(provider string, kinds ...PullRequestCheckKind) error {
	switch {
	case o.Run != nil && (provider != models.ConnectionTypeGithub || o.Kind != PullRequestCheckRun || strings.TrimSpace(o.Run.ExternalID) == ""):
		return fmt.Errorf("structured output requires a GitHub check run with an external ID")
	case o.Run != nil && (len(o.Run.Annotations) > 50 || (o.Run.InProgress && (o.Run.Cancelled || o.Status.State != CommitStatePending))):
		return fmt.Errorf("invalid check run state or more than 50 annotations")
	case o.Number < 0 || (o.Number == 0 && o.Run == nil):
		return fmt.Errorf("pull request check needs a positive pull request number")
	case !slices.Contains(kinds, o.Kind):
		return fmt.Errorf("%s: unsupported pull request check kind %q", provider, o.Kind)
	case (o.HeadSHA != "" || o.Kind != PullRequestCheckAzureStatus) && !fullSHAPattern.MatchString(o.HeadSHA):
		return fmt.Errorf("pull request check needs a full head SHA")
	case o.CheckRunID < 0 || (o.CheckRunID != 0 && o.Kind != PullRequestCheckRun):
		return fmt.Errorf("check run ID must be positive and is only accepted for GitHub Check Runs")
	case o.ExternalCheckID != 0 && o.Kind != PullRequestCheckExternalStatus:
		return fmt.Errorf("external check ID is only accepted for GitLab external checks")
	case o.PipelineID < 0 || (o.PipelineID != 0 && (provider != models.ConnectionTypeGitlab || o.Kind != PullRequestCheckCommitStatus)):
		return fmt.Errorf("pipeline ID must be positive and is only accepted for GitLab pipeline statuses")
	case o.AllowSupersededHead && o.Kind != PullRequestCheckAzureStatus:
		return fmt.Errorf("a superseded head is only accepted for Azure pull request statuses")
	}
	switch o.Status.State {
	case CommitStatePending, CommitStateSuccess, CommitStateFailure, CommitStateError:
	default:
		return fmt.Errorf("unknown pull request check state %q", o.Status.State)
	}
	if o.Kind == PullRequestCheckExternalStatus {
		if o.ExternalCheckID <= 0 {
			return fmt.Errorf("GitLab external checks need a positive external check ID")
		}
		if o.Status.Context != "" || o.Status.Description != "" || o.Status.TargetURL != "" {
			return fmt.Errorf("GitLab external checks accept only a state in the status")
		}
	} else if strings.TrimSpace(o.Status.Context) == "" {
		return fmt.Errorf("pull request check needs a context")
	}
	return nil
}

func (o PullRequestCheckOptions) validateHead(actual string) error {
	if actual != o.HeadSHA {
		return fmt.Errorf("pull request #%d head is %q, evaluated %q", o.Number, actual, o.HeadSHA)
	}
	return nil
}

func (c *restClient) writePullRequestCheck(ctx context.Context, request restRequest) (PullRequestCheckResult, error) {
	var result struct {
		ID int64 `json:"id"`
	}
	request.Out = &result
	if _, err := c.do(ctx, request); err != nil {
		return PullRequestCheckResult{}, err
	}
	if result.ID <= 0 {
		return PullRequestCheckResult{}, fmt.Errorf("%s API %s %s returned no pull request check ID", c.provider, request.Method, request.Endpoint)
	}
	return PullRequestCheckResult{ID: result.ID}, nil
}

func (p *githubProvider) SetPullRequestCheck(ctx context.Context, repo RepoURL, options PullRequestCheckOptions) (PullRequestCheckResult, error) {
	if err := options.validate(p.Type(), PullRequestCheckCommitStatus, PullRequestCheckRun); err != nil {
		return PullRequestCheckResult{}, err
	}
	if options.Number == 0 {
		return p.writeCheckRun(ctx, repo, options)
	}
	pr, err := p.GetPullRequest(ctx, repo, options.Number)
	if err != nil {
		return PullRequestCheckResult{}, err
	}
	if err := options.validateHead(pr.HeadSHA); err != nil {
		return PullRequestCheckResult{}, err
	}
	if options.Kind == PullRequestCheckRun {
		return p.writeCheckRun(ctx, repo, options)
	}
	request, err := p.commitStatusRequest(repo, options.HeadSHA, options.Status)
	if err != nil {
		return PullRequestCheckResult{}, err
	}
	return p.api.writePullRequestCheck(ctx, request)
}

func (p *githubProvider) writeCheckRun(ctx context.Context, repo RepoURL, options PullRequestCheckOptions) (PullRequestCheckResult, error) {
	status := options.Status
	body := map[string]any{"status": "queued"}
	if status.State != CommitStatePending {
		body["status"], body["conclusion"] = "completed", "failure"
		if status.State == CommitStateSuccess {
			body["conclusion"] = "success"
		}
	}
	if status.Description != "" {
		body["output"] = map[string]string{"title": status.Context, "summary": status.Description}
	}
	if run := options.Run; run != nil {
		body["external_id"] = run.ExternalID
		if run.InProgress {
			body["status"] = "in_progress"
		}
		if run.Cancelled {
			body["status"], body["conclusion"] = "completed", "cancelled"
		}
		output := map[string]any{"title": cmp.Or(run.Title, status.Context), "summary": cmp.Or(status.Description, status.Context)}
		if len(run.Annotations) > 0 {
			output["annotations"] = run.Annotations
		}
		body["output"] = output
	}
	if status.TargetURL != "" {
		body["details_url"] = status.TargetURL
	}
	endpoint := p.repoEndpoint(repo, "/check-runs")
	if options.CheckRunID == 0 {
		body["name"], body["head_sha"] = status.Context, options.HeadSHA
		return p.api.writePullRequestCheck(ctx, restRequest{Method: http.MethodPost, Endpoint: endpoint, Body: body})
	}
	endpoint = p.repoEndpoint(repo, fmt.Sprintf("/check-runs/%d", options.CheckRunID))
	var run struct {
		ID         int64  `json:"id"`
		Name       string `json:"name"`
		HeadSHA    string `json:"head_sha"`
		ExternalID string `json:"external_id"`
		Status     string `json:"status"`
	}
	if _, err := p.api.do(ctx, restRequest{Method: http.MethodGet, Endpoint: endpoint, Out: &run}); err != nil {
		return PullRequestCheckResult{}, err
	}
	if options.Run != nil && (options.Run.ExternalID != run.ExternalID || run.Status == "completed") {
		return PullRequestCheckResult{}, fmt.Errorf("GitHub check run %d belongs to another execution or is complete", run.ID)
	}
	if run.ID != options.CheckRunID || run.Name != status.Context || run.HeadSHA != options.HeadSHA {
		return PullRequestCheckResult{}, fmt.Errorf("GitHub check run %d does not match %q on %s", options.CheckRunID, status.Context, options.HeadSHA)
	}
	result, err := p.api.writePullRequestCheck(ctx, restRequest{Method: http.MethodPatch, Endpoint: endpoint, Body: body})
	if err == nil && result.ID != options.CheckRunID {
		return PullRequestCheckResult{}, fmt.Errorf("GitHub returned check run %d after updating %d", result.ID, options.CheckRunID)
	}
	return result, err
}

func (p *azureProvider) SetPullRequestCheck(ctx context.Context, repo RepoURL, options PullRequestCheckOptions) (PullRequestCheckResult, error) {
	if err := options.validate(p.Type(), PullRequestCheckAzureStatus); err != nil {
		return PullRequestCheckResult{}, err
	}
	body := azureStatusBody(options.Status, azureCommitStates[options.Status.State])
	if options.HeadSHA != "" {
		iterations, err := p.pullIterations(ctx, repo, options.Number)
		if err != nil {
			return PullRequestCheckResult{}, err
		}
		if len(iterations) == 0 {
			return PullRequestCheckResult{}, fmt.Errorf("pull request #%d has no Azure iterations for its evaluated head", options.Number)
		}
		if options.AllowSupersededHead {
			if evaluated := slices.DeleteFunc(slices.Clone(iterations), func(i azurePullIteration) bool { return i.Source.ID != options.HeadSHA }); len(evaluated) > 0 {
				iterations = evaluated
			}
		}
		latest := slices.MaxFunc(iterations, func(a, b azurePullIteration) int { return cmp.Compare(a.ID, b.ID) })
		if latest.ID <= 0 {
			return PullRequestCheckResult{}, fmt.Errorf("pull request #%d returned invalid Azure iteration ID %d", options.Number, latest.ID)
		}
		if err := options.validateHead(latest.Source.ID); err != nil {
			return PullRequestCheckResult{}, err
		}
		body["iterationId"] = latest.ID
	}
	endpoint := p.pullEndpoint(repo, fmt.Sprintf("/%d/statuses", options.Number))
	return p.api.writePullRequestCheck(ctx, restRequest{Method: http.MethodPost, Endpoint: endpoint, Body: body})
}

func (p *gitlabProvider) SetPullRequestCheck(ctx context.Context, repo RepoURL, options PullRequestCheckOptions) (PullRequestCheckResult, error) {
	if err := options.validate(p.Type(), PullRequestCheckCommitStatus, PullRequestCheckExternalStatus); err != nil {
		return PullRequestCheckResult{}, err
	}
	if options.Kind == PullRequestCheckExternalStatus {
		state := "failed"
		switch options.Status.State {
		case CommitStatePending:
			state = "pending"
		case CommitStateSuccess:
			state = "passed"
		}
		body := map[string]any{"sha": options.HeadSHA, "external_status_check_id": options.ExternalCheckID, "status": state}
		endpoint := p.mrEndpoint(repo, fmt.Sprintf("/%d/status_check_responses", options.Number))
		if _, err := p.api.do(ctx, restRequest{Method: http.MethodPost, Endpoint: endpoint, Body: body}); err != nil {
			return PullRequestCheckResult{}, err
		}
		return PullRequestCheckResult{ID: options.ExternalCheckID}, nil
	}
	mr, err := p.getMergeRequest(ctx, repo, options.Number)
	if err != nil {
		return PullRequestCheckResult{}, err
	}
	if err := options.validateHead(mr.SHA); err != nil {
		return PullRequestCheckResult{}, err
	}
	if mr.SourceID <= 0 || mr.SourceBranch == "" {
		return PullRequestCheckResult{}, fmt.Errorf("GitLab merge request !%d has no source project or branch", options.Number)
	}
	body := gitlabStatusBody(options.Status, gitlabCommitStates[options.Status.State])
	body["ref"] = mr.SourceBranch
	if options.PipelineID != 0 {
		body["pipeline_id"] = options.PipelineID
	}
	endpoint := p.api.endpoint(fmt.Sprintf("/api/v4/projects/%d/statuses/%s", mr.SourceID, url.PathEscape(options.HeadSHA)), nil)
	return p.api.writePullRequestCheck(ctx, restRequest{Method: http.MethodPost, Endpoint: endpoint, Body: body})
}
