package pullrequeststest

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"sync"

	"github.com/flanksource/commons-db/git"
)

// Status is one commit status the provider was asked to set.
type Status struct {
	SHA    string
	Status git.CommitStatus
}

// Comment is one comment the provider was asked to add, with its latest body.
type Comment struct {
	Number int
	Body   string
}

// Provider is an in-memory hosted provider of one repository. It serves Pulls
// and records every call; a non-nil error field fails that call.
type Provider struct {
	git.Provider

	mu         sync.Mutex
	TypeName   string
	Name       string // the provider's name for the repository, as a head repository spells it
	Pulls      map[int]git.PullRequest
	Activity   map[int][]git.PullRequestActivity
	Labels     map[int][]string
	Review     map[int]git.PullRequestReview
	ChecksFunc func(git.PullRequest) ([]git.PullRequestCheck, error)

	ListErr, GetErr, ActivityErr, ReviewErr, LabelsErr, StatusErr, PullStatusErr, CommentErr error

	Lists    []git.ListPullRequestsOptions
	Gets     []int
	Checked  []int
	Statuses []Status
	Comments []Comment
	// PullStatuses are the Azure pull request statuses set.
	PullStatuses []git.PullRequestCheckOptions
	// Edits are the comment edits made.
	Edits []git.PullRequestCommentEdit
	// BeforeEdit fails an edit, and AfterEdit follows one; both run outside
	// the provider's lock, so a spec can write to it as another client would.
	BeforeEdit func(git.PullRequestCommentEdit) error
	AfterEdit  func(git.PullRequestCommentEdit)

	refused map[int]bool // indexes of Comments that CommentErr refused
}

// NewProvider is an empty provider reporting itself as GitHub.
func NewProvider() *Provider {
	return &Provider{TypeName: "github", Pulls: map[int]git.PullRequest{}, Activity: map[int][]git.PullRequestActivity{},
		Labels: map[int][]string{}, Review: map[int]git.PullRequestReview{}}
}

// Set stores pull, replacing the one with its number.
func (p *Provider) Set(pulls ...git.PullRequest) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, pull := range pulls {
		p.Pulls[pull.Number] = pull
	}
}

// Remove forgets the pull requests numbered numbers, so reading one is a 404.
func (p *Provider) Remove(numbers ...int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, number := range numbers {
		delete(p.Pulls, number)
	}
}

// Calls returns the lists and gets made so far.
func (p *Provider) Calls() ([]git.ListPullRequestsOptions, []int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.Lists), slices.Clone(p.Gets)
}

// Recorded returns the statuses and comments posted so far.
func (p *Provider) Recorded() ([]Status, []Comment) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.Statuses), slices.Clone(p.Comments)
}

// ResetCalls forgets the recorded lists, gets and checks.
func (p *Provider) ResetCalls() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.Lists, p.Gets, p.Checked = nil, nil, nil
}

// With runs change under the provider's lock, to script its fields during a spec.
func (p *Provider) With(change func(*Provider)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	change(p)
}

// Repository is the provider's own name for the repository, Name.
func (p *Provider) Repository(context.Context, git.RepoURL) (git.RepositoryInfo, error) {
	return git.RepositoryInfo{Name: p.Name, FullName: p.Name}, nil
}

func (p *Provider) Type() string               { return p.TypeName }
func (p *Provider) SupportsPullRequests() bool { return true }

func notFound(number int) error {
	return &git.APIError{Provider: "fake", Method: http.MethodGet, URL: fmt.Sprintf("/pulls/%d", number), StatusCode: http.StatusNotFound}
}

func (p *Provider) ListPullRequests(_ context.Context, _ git.RepoURL, options git.ListPullRequestsOptions) ([]git.PullRequest, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.Lists = append(p.Lists, options)
	if p.ListErr != nil {
		return nil, p.ListErr
	}
	state := cmp.Or(options.State, git.PullRequestOpen)
	var out []git.PullRequest
	for _, pull := range p.Pulls {
		if pull.State == state && (options.Base == "" || pull.Base == options.Base) && (options.Head == "" || pull.Head == options.Head) &&
			!pull.ClosedAt.Before(options.ClosedSince) {
			out = append(out, pull)
		}
	}
	slices.SortFunc(out, func(a, b git.PullRequest) int { return cmp.Compare(b.Number, a.Number) })
	if options.Limit > 0 && len(out) > options.Limit {
		out = out[:options.Limit]
	}
	return out, nil
}

func (p *Provider) GetPullRequest(_ context.Context, _ git.RepoURL, number int) (git.PullRequest, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.Gets = append(p.Gets, number)
	if p.GetErr != nil {
		return git.PullRequest{}, p.GetErr
	}
	pull, ok := p.Pulls[number]
	if !ok {
		return git.PullRequest{}, notFound(number)
	}
	return pull, nil
}

func (p *Provider) ListPullRequestActivity(_ context.Context, _ git.RepoURL, number int) ([]git.PullRequestActivity, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ActivityErr != nil {
		return nil, p.ActivityErr
	}
	if _, ok := p.Pulls[number]; !ok {
		return nil, notFound(number)
	}
	activity := slices.Clone(p.Activity[number])
	for i, comment := range p.Comments {
		if comment.Number == number && !p.refused[i] {
			activity = append(activity, git.PullRequestActivity{Kind: git.PullRequestComment, Body: comment.Body,
				ID: strconv.Itoa(i), URL: commentURL(number, i)})
		}
	}
	return activity, nil
}

func commentURL(number, index int) string {
	return fmt.Sprintf("https://example.test/pull/%d#comment-%d", number, index+1)
}

func (p *Provider) PullRequestReview(_ context.Context, _ git.RepoURL, number int) (git.PullRequestReview, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ReviewErr != nil {
		return git.PullRequestReview{}, p.ReviewErr
	}
	return p.Review[number], nil
}

func (p *Provider) PullRequestLabels(_ context.Context, _ git.RepoURL, number int) ([]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.LabelsErr != nil {
		return nil, p.LabelsErr
	}
	return slices.Clone(p.Labels[number]), nil
}

// PullRequestChecks calls ChecksFunc outside the lock, so a spec can measure
// how many reads run at once; without one a pull request has no checks.
func (p *Provider) PullRequestChecks(_ context.Context, _ git.RepoURL, pull git.PullRequest) ([]git.PullRequestCheck, error) {
	p.mu.Lock()
	p.Checked = append(p.Checked, pull.Number)
	checks := p.ChecksFunc
	p.mu.Unlock()
	if checks == nil {
		return []git.PullRequestCheck{}, nil
	}
	return checks(pull)
}

func (p *Provider) SetCommitStatus(_ context.Context, _ git.RepoURL, sha string, status git.CommitStatus) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.Statuses = append(p.Statuses, Status{SHA: sha, Status: status})
	return p.StatusErr
}

func (p *Provider) SetPullRequestCheck(_ context.Context, _ git.RepoURL, options git.PullRequestCheckOptions) (git.PullRequestCheckResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.PullStatuses = append(p.PullStatuses, options)
	return git.PullRequestCheckResult{ID: int64(len(p.PullStatuses))}, p.PullStatusErr
}

func (p *Provider) CommentPullRequest(_ context.Context, _ git.RepoURL, number int, body string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	index := len(p.Comments)
	p.Comments = append(p.Comments, Comment{Number: number, Body: body})
	if p.CommentErr != nil {
		if p.refused == nil {
			p.refused = map[int]bool{}
		}
		p.refused[index] = true
		return "", p.CommentErr
	}
	return commentURL(number, index), nil
}

func (p *Provider) EditPullRequestComment(_ context.Context, _ git.RepoURL, number int, edit git.PullRequestCommentEdit) error {
	if p.BeforeEdit != nil {
		if err := p.BeforeEdit(edit); err != nil {
			return err
		}
	}
	p.mu.Lock()
	index, err := strconv.Atoi(edit.ID)
	if err != nil || index < 0 || index >= len(p.Comments) || p.Comments[index].Number != number {
		p.mu.Unlock()
		return notFound(number)
	}
	p.Comments[index].Body = edit.Body
	p.Edits = append(p.Edits, edit)
	after := p.AfterEdit
	p.mu.Unlock()
	if after != nil {
		after(edit)
	}
	return nil
}
