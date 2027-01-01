package githubevents

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/flanksource/commons-db/git"
)

// Repositories is the Source and Lister that reads each repository through the
// git.Repository Open returns for its full name.
type Repositories struct {
	Open func(ctx context.Context, repository string) (*git.Repository, error)
	// List is every repository to keep in the caches, such as all of a GitHub App's
	// installation (git.Client's ListRepositories). Only a Refresher needs it.
	List func(ctx context.Context) ([]git.RepositoryInfo, error)
}

func (r Repositories) Repositories(ctx context.Context) ([]git.RepositoryInfo, error) {
	if r.List == nil {
		return nil, errors.New("github events: Repositories.List is not set")
	}
	return r.List(ctx)
}

func (r Repositories) OpenPullRequests(ctx context.Context, repository string) ([]git.PullRequest, error) {
	repo, err := r.hosted(ctx, repository)
	if err != nil {
		return nil, err
	}
	return repo.Provider.ListPullRequests(ctx, repo.URL, git.ListPullRequestsOptions{State: git.PullRequestOpen, Limit: math.MaxInt})
}

func (r Repositories) Branches(ctx context.Context, repository string) (map[string]string, error) {
	repo, err := r.Open(ctx, repository)
	if err != nil {
		return nil, err
	}
	refs, err := repo.LsRemote(git.WithFreshRefs(ctx))
	if err != nil {
		return nil, err
	}
	tips := make(map[string]string, len(refs.Branches))
	for _, ref := range refs.Branches {
		tips[ref.Name] = ref.SHA
	}
	return tips, nil
}

func (r Repositories) hosted(ctx context.Context, repository string) (*git.Repository, error) {
	repo, err := r.Open(ctx, repository)
	if err != nil {
		return nil, err
	}
	if repo.Provider == nil || !repo.Provider.SupportsPullRequests() {
		return nil, fmt.Errorf("%s: %w", repository, git.ErrPullRequestsUnsupported)
	}
	return repo, nil
}

func (r Repositories) PullRequest(ctx context.Context, repository string, number int) (git.PullRequest, error) {
	repo, err := r.hosted(ctx, repository)
	if err != nil {
		return git.PullRequest{}, err
	}
	return repo.Provider.GetPullRequest(ctx, repo.URL, number)
}

func (r Repositories) BranchTip(ctx context.Context, repository, branch string) (string, bool, error) {
	tips, err := r.Branches(ctx, repository)
	if err != nil {
		return "", false, err
	}
	sha, exists := tips[branch]
	return sha, exists, nil
}
