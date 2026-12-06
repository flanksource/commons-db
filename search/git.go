package search

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"

	"github.com/flanksource/commons-db/git"
)

// Repository is one repository to search: Ref is the branch whose history commits are matched in (empty is the
// remote HEAD), Name labels its sources (default the repository's host and full name), Labels are copied onto every hit.
type Repository struct {
	Name       string
	Repository *git.Repository
	Cache      *git.Cache
	Ref        string
	Labels     map[string]string
}

func (r Repository) name() string {
	if r.Name != "" {
		return r.Name
	}
	repo := r.Repository.URL
	if host := repo.WebHost(); host != "" {
		return strings.ToLower(host) + "/" + repo.FullName()
	}
	return repo.FullName()
}

// label copies the repository's labels onto each hit.
func (r Repository) label(hits []Hit) []Hit {
	for i := range hits {
		if len(r.Labels) > 0 {
			hits[i].Labels = maps.Clone(r.Labels)
		}
	}
	return hits
}

// PullRequestSource searches a repository's pull requests through its provider: a pull request number, or a pull
// request URL of this repository, is read live; any text is matched against the titles of up to ListLimit open
// pull requests (default 100). A plain git remote has no pull requests and is skipped.
type PullRequestSource struct {
	Repository
	ListLimit int
}

func (s PullRequestSource) Name() string { return s.name() }
func (PullRequestSource) Kind() Kind     { return KindPullRequest }

func (s PullRequestSource) Search(ctx context.Context, query Query) ([]Hit, error) {
	provider := s.Repository.Repository.Provider
	if provider == nil || !provider.SupportsPullRequests() {
		return nil, fmt.Errorf("pull requests: %w", ErrUnsupported)
	}
	repo := s.Repository.Repository.URL
	var hits []Hit
	if ref, ok := query.Ref(RefPullRequest, RefPullRequestURL); ok {
		if ref.Repo != nil && (ref.Repo.Provider != repo.Provider || !sameRepository(*ref.Repo, repo)) {
			return nil, nil
		}
		pr, err := provider.GetPullRequest(ctx, repo, ref.Number)
		hit := Hit{ID: "#" + strconv.Itoa(ref.Number), Number: ref.Number, Live: true, Repository: repo.FullName()}
		if err != nil {
			hit.Error = git.Redact(err.Error())
		} else {
			hit = s.pullRequestHit(pr)
			hit.Live = true
		}
		return s.label(append(hits, hit)), nil
	}
	open, err := provider.ListPullRequests(ctx, repo, git.ListPullRequestsOptions{State: git.PullRequestOpen, Limit: s.ListLimit})
	if errors.Is(err, git.ErrPullRequestsUnsupported) {
		return nil, fmt.Errorf("pull requests: %w", ErrUnsupported)
	}
	if err != nil {
		return nil, errors.New(git.Redact(err.Error()))
	}
	for _, pr := range open {
		if Matches(query.Text, pr.Title, pr.Head, "#"+strconv.Itoa(pr.Number)) {
			hits = append(hits, s.pullRequestHit(pr))
		}
	}
	return s.label(hits), nil
}

func (s PullRequestSource) pullRequestHit(pr git.PullRequest) Hit {
	hit := Hit{
		ID: "#" + strconv.Itoa(pr.Number), Number: pr.Number, Title: pr.Title, Status: string(pr.State),
		StatusCategory: pullRequestCategories[pr.State], Author: pr.Author, URL: pr.URL, SHA: pr.HeadSHA,
		Base: pr.Base, Head: pr.Head, Repository: s.Repository.Repository.URL.FullName(),
	}
	if date := pr.UpdatedAt; !date.IsZero() {
		hit.Date = &date
	} else if date := pr.CreatedAt; !date.IsZero() {
		hit.Date = &date
	}
	return hit
}

var pullRequestCategories = map[git.PullRequestState]string{git.PullRequestOpen: "in_progress", git.PullRequestMerged: "done", git.PullRequestClosed: "done"}

// CommitSource searches the history of a repository's Ref in the cached mirror: a SHA, or a commit URL of this
// repository, matches the commits whose SHA starts with it (a full SHA off the branch is read directly); any text
// is matched against the subject and body of the newest Scan commits (default 500).
type CommitSource struct {
	Repository
	Scan int
}

func (s CommitSource) Name() string { return s.name() }
func (CommitSource) Kind() Kind     { return KindCommit }

func (s CommitSource) Search(ctx context.Context, query Query) ([]Hit, error) {
	if s.Cache == nil {
		return nil, fmt.Errorf("commit source %s has no git cache", s.Name())
	}
	repo := s.Repository.Repository
	sha := ""
	if ref, ok := query.Ref(RefSHA, RefCommitURL); ok {
		if ref.Repo != nil && !sameRepository(*ref.Repo, repo.URL) {
			return nil, nil
		}
		sha = ref.Value
	}
	scan := s.Scan
	if scan <= 0 {
		scan = 500
	}
	commits, err := s.Cache.History(ctx, repo, s.Ref, git.HistoryOptions{Detail: git.HistoryMetadata, Limit: scan})
	if err != nil {
		return nil, errors.New(git.Redact(err.Error()))
	}
	var hits []Hit
	for _, commit := range commits {
		switch {
		case sha != "" && strings.HasPrefix(commit.SHA, sha):
			hit := s.commitHit(commit)
			hit.Live = true
			hits = append(hits, hit)
		case Matches(query.Text, commit.Subject, commit.Body):
			hits = append(hits, s.commitHit(commit))
		}
	}
	if len(sha) == 40 && !containsSHA(hits, sha) {
		direct, err := s.Cache.History(ctx, repo, sha, git.HistoryOptions{Detail: git.HistoryMetadata, Limit: 1})
		hit := Hit{ID: sha[:7], SHA: sha, Live: true, Repository: repo.URL.FullName()}
		if err != nil {
			hit.Error = git.Redact(err.Error())
		} else if len(direct) == 1 {
			hit = s.commitHit(direct[0])
			hit.Live = true
		}
		hits = append(hits, hit)
	}
	return s.label(hits), nil
}

func containsSHA(hits []Hit, sha string) bool {
	for _, hit := range hits {
		if hit.SHA == sha {
			return true
		}
	}
	return false
}

func (s CommitSource) commitHit(commit git.Commit) Hit {
	repo := s.Repository.Repository.URL
	hit := Hit{ID: commit.SHA[:min(7, len(commit.SHA))], SHA: commit.SHA, Title: commit.Subject, Author: commit.Author.Name, Repository: repo.FullName()}
	if !commit.Date.IsZero() {
		date := commit.Date
		hit.Date = &date
	}
	url, err := repo.CommitURL(commit.SHA)
	switch {
	case err == nil:
		hit.URL = url
	case !errors.Is(err, git.ErrNoCommitView):
		hit.Error = err.Error()
	}
	return hit
}
