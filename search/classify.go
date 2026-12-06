// Package search finds the external references a person types into a search box: Jira-style issues, pull
// requests and commits of a GitHub, GitLab or Azure DevOps repository. Classify detects what the text names (an
// issue key, a commit SHA, a pull request number or URL, a commit URL); each Source looks the detected references
// up live and matches the rest as free text; Search runs the sources a caller may see and ranks the hits.
package search

import (
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/commons-db/models"
)

// RefKind is what a piece of text was detected to name.
type RefKind string

const (
	RefIssueKey       RefKind = "issue-key"
	RefSHA            RefKind = "sha"
	RefPullRequest    RefKind = "pull-request"
	RefPullRequestURL RefKind = "pull-request-url"
	RefCommitURL      RefKind = "commit-url"
)

// Ref is one reference Classify detected. Value is the normalised key (upper case), SHA (lower case) or pull
// request number; Repo is the repository a URL names, nil otherwise.
type Ref struct {
	Kind   RefKind
	Value  string
	Number int
	Repo   *git.RepoURL
}

// NotIssueKeyProjects are "projects" that match the key grammar but are encodings, hashes or standards
// (UTF-8, SHA-256, ...); text naming one is not an issue key. Kept equal to gavel's externalissues list.
var NotIssueKeyProjects = []string{"UTF", "ISO", "SHA", "MD", "CP", "WINDOWS", "RFC", "HTTP", "TLS", "SSL", "AES", "RSA", "X"}

var (
	issueKey       = regexp.MustCompile(`^([A-Z][A-Z0-9_]*)-[1-9][0-9]*$`)
	shaText        = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
	pullRequestRef = regexp.MustCompile(`(?i)^(?:#|!|pr\s*#?\s*)([1-9][0-9]*)$`)
	commitPath     = regexp.MustCompile(`^(https?://.+?)/(?:-/)?commits?/([0-9a-fA-F]{7,40})/?$`)
)

// IsIssueKey reports whether text is exactly one Jira-style issue key (PROJECT-123, any case) of a project that
// is not in NotIssueKeyProjects.
func IsIssueKey(text string) bool {
	match := issueKey.FindStringSubmatch(strings.ToUpper(strings.TrimSpace(text)))
	return match != nil && !slices.Contains(NotIssueKeyProjects, match[1])
}

// Classify detects the references text names: an issue key, a 7–40 character hex SHA, a pull request number
// (#12, !12, PR 12, PR#12), a pull request URL or a commit URL. Text naming none of them yields no refs and is
// matched as free text only.
func Classify(text string) []Ref {
	text = strings.TrimSpace(text)
	switch {
	case text == "":
		return nil
	case IsIssueKey(text):
		return []Ref{{Kind: RefIssueKey, Value: strings.ToUpper(text)}}
	case shaText.MatchString(strings.ToLower(text)):
		return []Ref{{Kind: RefSHA, Value: strings.ToLower(text)}}
	}
	if match := pullRequestRef.FindStringSubmatch(text); match != nil {
		if number, err := strconv.Atoi(match[1]); err == nil {
			return []Ref{{Kind: RefPullRequest, Value: match[1], Number: number}}
		}
	}
	repo, number, err := git.ParsePullRequestURL(text, "")
	if errors.Is(err, git.ErrNoPullRequestView) {
		repo, number, err = git.ParsePullRequestURL(text, models.ConnectionTypeGitlab)
	}
	if err == nil {
		return []Ref{{Kind: RefPullRequestURL, Value: strconv.Itoa(number), Number: number, Repo: &repo}}
	}
	if match := commitPath.FindStringSubmatch(text); match != nil {
		if repo, err := git.ParseRepoURL(match[1], ""); err == nil {
			return []Ref{{Kind: RefCommitURL, Value: strings.ToLower(match[2]), Repo: &repo}}
		}
	}
	return nil
}

// sameRepository compares repository URLs by web host and provider path, ignoring case and a .git suffix.
func sameRepository(a, b git.RepoURL) bool {
	norm := func(u git.RepoURL) string {
		return strings.ToLower(strings.Join([]string{u.WebHost(), u.Owner, u.Project, strings.TrimSuffix(u.Name, ".git")}, "/"))
	}
	return norm(a) == norm(b)
}
