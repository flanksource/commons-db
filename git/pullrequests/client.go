package pullrequests

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/flanksource/commons-db/models"

	"github.com/flanksource/commons-db/git"
)

// The writes of SetStatus, matched by its error when they are not confirmed.
var (
	ErrCommitStatus      = errors.New("commit status not confirmed")
	ErrPullRequestStatus = errors.New("pull request status not confirmed")
)

// Client is one repository's pull requests: its reads from L0 (Reader), and
// the provider calls that cannot be served from a cache, which name the
// pull request they act on.
type Client struct {
	Reader
	// Scope is the collection scope the client reads.
	Scope string
	// Repo is the repository, with the hosted provider every call goes to.
	Repo *git.Repository

	c *Collection
}

// Client opens scope's client, loading the scope on first use.
func (c *Collection) Client(ctx context.Context, scope string) (*Client, error) {
	tracked, err := c.load(ctx, scope)
	if err != nil {
		return nil, err
	}
	return &Client{Reader: c.Scope(scope), Scope: scope, Repo: tracked.source().Repository, c: c}, nil
}

// Read reads pull request number from the provider now, as a decision acting
// on its current head needs, and stores it in L0. One the provider does not
// know is collection.ErrNotFound.
func (cl *Client) Read(ctx context.Context, number int) (PullRequest, error) {
	return cl.c.refresh(ctx, cl.Scope, number)
}

// Activity is pull request number's comments and history, oldest first.
func (cl *Client) Activity(ctx context.Context, number int) ([]git.PullRequestActivity, error) {
	activity, err := cl.Repo.Provider.ListPullRequestActivity(ctx, cl.Repo.URL, number)
	if err != nil {
		return nil, fmt.Errorf("read pull request #%d activity of %s: %w", number, cl.Scope, err)
	}
	return activity, nil
}

// Review is pull request number's policies and reviewer votes. A GitHub or
// GitLab provider without review state reads as none; Azure DevOps always has
// it, so its absence is an error.
func (cl *Client) Review(ctx context.Context, number int) (*git.PullRequestReview, error) {
	reader, ok := cl.Repo.Provider.(git.PullRequestReviewReader)
	if !ok {
		if cl.Repo.URL.Provider == models.ConnectionTypeAzureDevops {
			return nil, fmt.Errorf("the Azure DevOps provider of %s does not expose pull request review state", cl.Scope)
		}
		return nil, nil
	}
	review, err := reader.PullRequestReview(ctx, cl.Repo.URL, number)
	if err != nil {
		return nil, fmt.Errorf("read pull request #%d review state of %s: %w", number, cl.Scope, err)
	}
	return &review, nil
}

// Labels are pull request number's labels.
func (cl *Client) Labels(ctx context.Context, number int) ([]string, error) {
	reader, ok := cl.Repo.Provider.(interface {
		PullRequestLabels(context.Context, git.RepoURL, int) ([]string, error)
	})
	if !ok {
		return nil, fmt.Errorf("the %s provider of %s does not expose pull request labels", cl.Repo.Provider.Type(), cl.Scope)
	}
	labels, err := reader.PullRequestLabels(ctx, cl.Repo.URL, number)
	if err != nil {
		return nil, fmt.Errorf("read pull request #%d labels of %s: %w", number, cl.Scope, err)
	}
	return labels, nil
}

// Checks are the checks and policies of pull's head.
func (cl *Client) Checks(ctx context.Context, pull git.PullRequest) ([]git.PullRequestCheck, error) {
	reader, ok := cl.Repo.Provider.(git.PullRequestChecksReader)
	if !ok {
		return nil, fmt.Errorf("the %s provider of %s does not expose pull request checks", cl.Repo.Provider.Type(), cl.Scope)
	}
	checks, err := reader.PullRequestChecks(ctx, cl.Repo.URL, pull)
	if err != nil {
		return nil, fmt.Errorf("read pull request #%d checks of %s: %w", pull.Number, cl.Scope, err)
	}
	return checks, nil
}

// Metadata is pull's metadata without checks, from what its read already
// carries, with the target branch at baseSHA (empty keeps the provider's). A
// provider whose listing lacks mergeability (GitHub) reads the pull request.
func (cl *Client) Metadata(ctx context.Context, pull git.PullRequest, baseSHA string) (*git.PullRequestMetadata, error) {
	metadata, err := git.ReadPullRequestMetadata(ctx, cl.Repo.Provider, cl.Repo.URL,
		git.PullRequestMetadataOptions{Number: pull.Number, BaseSHA: baseSHA, Listed: &pull, SkipChecks: true})
	if err != nil {
		return nil, fmt.Errorf("read pull request #%d metadata of %s: %w", pull.Number, cl.Scope, err)
	}
	return metadata, nil
}

// SetStatus posts status on commit sha, a head of pull request number. Azure
// DevOps shows and enforces only pull request statuses, so there it is posted
// on the pull request's iteration of sha too, whether or not it is the latest.
//
// Either write is attempted when the other fails. The error matches
// ErrCommitStatus, ErrPullRequestStatus or both, for the writes to retry
// through Repo.Provider; without a sha neither is attempted and it matches none.
func (cl *Client) SetStatus(ctx context.Context, number int, sha string, status git.CommitStatus) error {
	if strings.TrimSpace(sha) == "" {
		// Azure DevOps would take a status without a sha as one on every iteration.
		return fmt.Errorf("status %s on pull request #%d of %s needs a commit sha", status.Context, number, cl.Scope)
	}
	var problems []error
	if err := cl.Repo.Provider.SetCommitStatus(ctx, cl.Repo.URL, sha, status); err != nil {
		problems = append(problems, fmt.Errorf("%w: set commit status %s on %s of %s: %w", ErrCommitStatus, status.Context, sha, cl.Scope, err))
	}
	if cl.Repo.URL.Provider == models.ConnectionTypeAzureDevops {
		if err := cl.setAzureStatus(ctx, number, sha, status); err != nil {
			problems = append(problems, fmt.Errorf("%w: set status %s on pull request #%d of %s: %w", ErrPullRequestStatus, status.Context, number, cl.Scope, err))
		}
	}
	return errors.Join(problems...)
}

func (cl *Client) setAzureStatus(ctx context.Context, number int, sha string, status git.CommitStatus) error {
	writer, ok := cl.Repo.Provider.(git.PullRequestCheckWriter)
	if !ok {
		return errors.New("the Azure DevOps provider does not write pull request statuses")
	}
	_, err := writer.SetPullRequestCheck(ctx, cl.Repo.URL, git.PullRequestCheckOptions{Number: number, Kind: git.PullRequestCheckAzureStatus,
		HeadSHA: sha, Status: status, AllowSupersededHead: true})
	return err
}

// Comment adds body to pull request number and returns the comment's URL.
func (cl *Client) Comment(ctx context.Context, number int, body string) (string, error) {
	url, err := cl.Repo.Provider.CommentPullRequest(ctx, cl.Repo.URL, number, body)
	if err != nil {
		return "", fmt.Errorf("comment on pull request #%d of %s: %w", number, cl.Scope, err)
	}
	return url, nil
}

// EditComment replaces the body of a comment Activity returned.
func (cl *Client) EditComment(ctx context.Context, number int, edit git.PullRequestCommentEdit) error {
	editor, ok := cl.Repo.Provider.(git.PullRequestCommentEditor)
	if !ok {
		return fmt.Errorf("the %s provider of %s does not edit pull request comments", cl.Repo.Provider.Type(), cl.Scope)
	}
	if err := editor.EditPullRequestComment(ctx, cl.Repo.URL, number, edit); err != nil {
		return fmt.Errorf("edit comment %s of pull request #%d of %s: %w", edit.ID, number, cl.Scope, err)
	}
	return nil
}
