package git

import (
	"context"
	"fmt"
	"net/http"
)

// PullRequestLabelReader reads the label names attached to a pull request.
type PullRequestLabelReader interface {
	PullRequestLabels(context.Context, RepoURL, int) ([]string, error)
}

type pullRequestLabel struct {
	Name string `json:"name"`
}

func (p *githubProvider) PullRequestLabels(ctx context.Context, repo RepoURL, number int) ([]string, error) {
	var pull struct {
		Labels []pullRequestLabel `json:"labels"`
	}
	endpoint := p.repoEndpoint(repo, fmt.Sprintf("/pulls/%d", number))
	if _, err := p.api.do(ctx, restRequest{Method: http.MethodGet, Endpoint: endpoint, Out: &pull}); err != nil {
		return nil, err
	}
	return labelNames(pull.Labels), nil
}

func (p *gitlabProvider) PullRequestLabels(ctx context.Context, repo RepoURL, number int) ([]string, error) {
	var merge struct {
		Labels []string `json:"labels"`
	}
	endpoint := p.mrEndpoint(repo, fmt.Sprintf("/%d", number))
	if _, err := p.api.do(ctx, restRequest{Method: http.MethodGet, Endpoint: endpoint, Out: &merge}); err != nil {
		return nil, err
	}
	return merge.Labels, nil
}

func (p *azureProvider) PullRequestLabels(ctx context.Context, repo RepoURL, number int) ([]string, error) {
	var tags struct {
		Value []pullRequestLabel `json:"value"`
	}
	endpoint := p.pullEndpoint(repo, fmt.Sprintf("/%d/labels", number))
	if _, err := p.api.do(ctx, restRequest{Method: http.MethodGet, Endpoint: endpoint, Out: &tags}); err != nil {
		return nil, err
	}
	return labelNames(tags.Value), nil
}

func labelNames(labels []pullRequestLabel) []string {
	names := make([]string, 0, len(labels))
	for _, label := range labels {
		names = append(names, label.Name)
	}
	return names
}
