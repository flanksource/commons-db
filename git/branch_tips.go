package git

import (
	"context"
	"net/http"
	"strings"
	"time"
)

// BranchTip is the commit a branch points at, as its hosting provider
// describes it.
type BranchTip struct {
	Name    string
	SHA     string
	Author  string
	Subject string
	Date    time.Time
}

// BranchTipReader is a Provider that describes every branch's tip in one
// call. ls-remote names a tip only by SHA, so without one a listing cannot
// tell a repository's newest branches.
type BranchTipReader interface {
	BranchTips(ctx context.Context, repo RepoURL) ([]BranchTip, error)
}

// BranchTips reads the tips from the repository's branch statistics.
func (p *azureProvider) BranchTips(ctx context.Context, repo RepoURL) ([]BranchTip, error) {
	var page struct {
		Value []struct {
			Name   string `json:"name"`
			Commit struct {
				ID     string `json:"commitId"`
				Author struct {
					Name string `json:"name"`
				} `json:"author"`
				Committer struct {
					Date time.Time `json:"date"`
				} `json:"committer"`
				Comment string `json:"comment"`
			} `json:"commit"`
		} `json:"value"`
	}
	if _, err := p.api.do(ctx, restRequest{Method: http.MethodGet, Endpoint: p.repoEndpoint(repo, "/stats/branches"), Out: &page}); err != nil {
		return nil, err
	}
	tips := make([]BranchTip, len(page.Value))
	for i, branch := range page.Value {
		subject, _, _ := strings.Cut(branch.Commit.Comment, "\n")
		tips[i] = BranchTip{Name: branch.Name, SHA: branch.Commit.ID, Author: branch.Commit.Author.Name, Subject: subject, Date: branch.Commit.Committer.Date}
	}
	return tips, nil
}
