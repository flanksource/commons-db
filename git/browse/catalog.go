package browse

import (
	"context"
	"fmt"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/flanksource/commons-db/git"
)

func (s *Service) Repositories(ctx context.Context, request Request) ([]Repository, error) {
	client, _, err := s.client(ctx, request.Connection)
	if err != nil {
		return nil, err
	}
	repos, err := s.repositories(ctx, request.Connection, client)
	if err != nil {
		return nil, err
	}
	output := make([]Repository, 0, len(repos))
	for _, repo := range repos {
		output = append(output, Repository{Name: repo.Name, FullName: repo.FullName, Namespace: repo.Namespace,
			CloneURL: git.Redact(repo.CloneURL), WebURL: repo.WebURL, DefaultBranch: repo.DefaultBranch, Private: repo.Private, Archived: repo.Archived})
	}
	return output, nil
}

func (s *Service) Refs(ctx context.Context, request Request) (Refs, error) {
	client, repo, err := s.open(ctx, request)
	if err != nil {
		return Refs{}, err
	}
	var remote git.RemoteRefs
	tips := map[string]git.BranchTip{}
	group, groupCtx := errgroup.WithContext(ctx)
	group.Go(func() (err error) {
		remote, err = s.RemoteRefs(groupCtx, repo)
		return err
	})
	if reader, ok := client.Provider.(git.BranchTipReader); ok {
		group.Go(func() error {
			read, err := reader.BranchTips(groupCtx, repo.URL)
			if err != nil {
				return fmt.Errorf("read the branch tips of %s: %w", repo.URL.Redacted(), err)
			}
			for _, tip := range read {
				tips[tip.Name] = tip
			}
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return Refs{}, err
	}
	output := Refs{Branches: make([]Ref, 0, len(remote.Branches)), Tags: make([]Ref, 0, len(remote.Tags))}
	for _, ref := range remote.Branches {
		tip := tips[ref.Name]
		branch := Ref{Name: ref.Name, SHA: ref.SHA, Date: tip.Date}
		if tip.SHA == ref.SHA {
			branch.Author, branch.Subject = tip.Author, tip.Subject
		}
		output.Branches = append(output.Branches, branch)
	}
	for _, ref := range remote.Tags {
		output.Tags = append(output.Tags, Ref{Name: ref.Name, SHA: ref.SHA})
	}
	if remote.Head != nil {
		output.Head = &Ref{Name: remote.Head.Name, SHA: remote.Head.SHA}
	}
	return output, nil
}

// PullRequests lists the repository's open pull requests.
func (s *Service) PullRequests(ctx context.Context, request Request) ([]PullRequest, error) {
	opened, err := s.Open(ctx, request)
	if err != nil {
		return nil, err
	}
	if !opened.Client.Provider.SupportsPullRequests() {
		return nil, git.ErrPullRequestsUnsupported
	}
	pulls, err := opened.Client.Provider.ListPullRequests(ctx, opened.Repository.URL, git.ListPullRequestsOptions{Limit: request.Limit})
	if err != nil {
		return nil, err
	}
	output := make([]PullRequest, 0, len(pulls))
	for _, pull := range pulls {
		item := PullRequest{Number: pull.Number, Title: pull.Title, Name: pull.Head, SHA: pull.HeadSHA, Base: pull.Base,
			Author: pull.Author, Date: pull.UpdatedAt, URL: pull.URL}
		if !strings.EqualFold(pull.HeadRepository, opened.Name) {
			item.Repository = pull.HeadRepository
		}
		output = append(output, item)
	}
	return output, nil
}

func (s *Service) Pipelines(ctx context.Context, request Request) (git.Page[git.Pipeline], error) {
	client, repo, err := s.open(ctx, request)
	if err != nil {
		return git.Page[git.Pipeline]{}, err
	}
	provider, err := git.PipelineAPI(client.Provider)
	if err != nil {
		return git.Page[git.Pipeline]{}, err
	}
	return provider.ListPipelines(ctx, git.PipelineOptions{Repository: repo.URL, Cursor: request.Cursor, Limit: request.Limit})
}

func (s *Service) Executions(ctx context.Context, request Request) (git.Page[git.PipelineExecution], error) {
	client, repo, err := s.open(ctx, request)
	if err != nil {
		return git.Page[git.PipelineExecution]{}, err
	}
	provider, err := git.PipelineAPI(client.Provider)
	if err != nil {
		return git.Page[git.PipelineExecution]{}, err
	}
	return provider.ListPipelineExecutions(ctx, git.PipelineOptions{Repository: repo.URL, Pipeline: request.Pipeline, Branch: request.Branch, Cursor: request.Cursor, Limit: request.Limit})
}
