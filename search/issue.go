package search

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/flanksource/commons-db/jira"
)

// IssueSource searches Jira-style issues. Known lists the issues the host already knows (with their cached
// titles), matched as free text by key and title; Lookup reads one key live and runs when the text is an issue
// key, so an issue nobody knows is still found. Either may be nil, not both.
type IssueSource struct {
	SourceName string
	Known      func(ctx context.Context) ([]Hit, error)
	Lookup     func(ctx context.Context, key string) (Hit, error)
}

func (s IssueSource) Name() string { return cmpOr(s.SourceName, "jira") }
func (IssueSource) Kind() Kind     { return KindIssue }

// Search answers the live lookup first (Known when the host knows the key too; a failed read is the hit's Error),
// then every known issue whose key or title holds the text.
func (s IssueSource) Search(ctx context.Context, query Query) ([]Hit, error) {
	if s.Known == nil && s.Lookup == nil {
		return nil, fmt.Errorf("issue source %s has neither known issues nor a lookup", s.Name())
	}
	var known []Hit
	if s.Known != nil {
		var err error
		if known, err = s.Known(ctx); err != nil {
			return nil, err
		}
	}
	var hits []Hit
	if ref, ok := query.Ref(RefIssueKey); ok && s.Lookup != nil {
		hit, err := s.Lookup(ctx, ref.Value)
		if err != nil {
			hit = Hit{Error: err.Error()}
		}
		hit.ID, hit.Live = ref.Value, true
		hit.Known = slices.ContainsFunc(known, func(k Hit) bool { return k.ID == ref.Value })
		hits = append(hits, hit)
	}
	for _, hit := range known {
		if Matches(query.Text, hit.ID, hit.Title) {
			hit.Known = true
			hits = append(hits, hit)
		}
	}
	return hits, nil
}

// JiraLookup reads an issue straight from Jira for a host with no cache of its own: its summary, status and status
// category (todo, in_progress, done), and its browse URL.
func JiraLookup(client *jira.Client) func(ctx context.Context, key string) (Hit, error) {
	return func(ctx context.Context, key string) (Hit, error) {
		raw, err := client.GetIssue(ctx, jira.GetIssueOptions{Key: key, Fields: []string{"summary", "status"}})
		if err != nil {
			return Hit{}, err
		}
		var issue struct {
			Fields struct {
				Summary string `json:"summary"`
				Status  struct {
					Name     string `json:"name"`
					Category struct {
						Key string `json:"key"`
					} `json:"statusCategory"`
				} `json:"status"`
			} `json:"fields"`
		}
		if err := json.Unmarshal(raw, &issue); err != nil {
			return Hit{}, fmt.Errorf("decode jira issue %s: %w", key, err)
		}
		return Hit{
			ID: key, Title: issue.Fields.Summary, Status: issue.Fields.Status.Name,
			StatusCategory: jiraCategories[issue.Fields.Status.Category.Key], URL: client.Site() + "/browse/" + key,
		}, nil
	}
}

// jiraCategories maps Jira's status category keys onto the provider-neutral categories.
var jiraCategories = map[string]string{"new": "todo", "indeterminate": "in_progress", "done": "done"}
