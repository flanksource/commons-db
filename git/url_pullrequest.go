package git

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/flanksource/commons-db/models"
)

var ErrNoPullRequestView = errors.New("no web pull request view")

// pullRequestPath is a pull request's web path suffix on each provider:
// Azure DevOps …/_git/{repo}/pullrequest/{n}, GitHub …/pull/{n}, GitLab …/-/merge_requests/{n}.
var pullRequestPath = regexp.MustCompile(`^(/.+?)/(pullrequest|pull|-/merge_requests)/([1-9][0-9]*)/?$`)

var pullRequestProviders = map[string]string{
	"pullrequest":      models.ConnectionTypeAzureDevops,
	"pull":             models.ConnectionTypeGithub,
	"-/merge_requests": models.ConnectionTypeGitlab,
}

// PullRequestURL is the web page of pull request n on the repository's provider.
func (u RepoURL) PullRequestURL(n int) (string, error) {
	if n <= 0 {
		return "", fmt.Errorf("pull request URL: the number must be positive, got %d", n)
	}
	switch u.Provider {
	case models.ConnectionTypeGithub:
		return fmt.Sprintf("%s/pull/%d", u.webBase(), n), nil
	case models.ConnectionTypeGitlab:
		return fmt.Sprintf("%s/-/merge_requests/%d", u.webBase(), n), nil
	case models.ConnectionTypeAzureDevops:
		return fmt.Sprintf("%s/pullrequest/%d", u.azureWebBase(), n), nil
	}
	return "", ErrNoPullRequestView
}

// ParsePullRequestURL reads a pull request's web URL back into its repository
// and number. providerHint is as for ParseRepoURL.
func ParsePullRequestURL(raw, providerHint string) (RepoURL, int, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" {
		return RepoURL{}, 0, fmt.Errorf("%s is not a pull request web URL", Redact(raw))
	}
	match := pullRequestPath.FindStringSubmatch(u.EscapedPath())
	if match == nil {
		return RepoURL{}, 0, fmt.Errorf("%s is not a pull request URL (…/pullrequest/<n>, …/pull/<n> or …/-/merge_requests/<n>)", Redact(raw))
	}
	origin := url.URL{Scheme: u.Scheme, Host: u.Host, User: u.User}
	repo, err := ParseRepoURL(origin.String()+match[1], providerHint)
	if err != nil {
		return RepoURL{}, 0, err
	}
	if repo.Provider == models.ConnectionTypeGit {
		return RepoURL{}, 0, fmt.Errorf("%s: %w", Redact(raw), ErrNoPullRequestView)
	}
	if repo.Provider != pullRequestProviders[match[2]] {
		return RepoURL{}, 0, fmt.Errorf("%s is not a %s pull request URL", Redact(raw), repo.Provider)
	}
	number, err := strconv.Atoi(match[3])
	if err != nil {
		return RepoURL{}, 0, fmt.Errorf("pull request number in %s: %w", Redact(raw), err)
	}
	return repo, number, nil
}
