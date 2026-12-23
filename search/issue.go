package search

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/flanksource/commons-db/jira"
)

// IssueSource searches Jira-style issues. Known lists the issues the host already knows (with their cached
// titles), matched as free text by key and title; Lookup reads one key live and runs when the text is an issue
// key, so an issue nobody knows is still found. Either may be nil, not both. Text, when set, ranks the known issues by
// what they say, after those whose key holds the text.
type IssueSource struct {
	SourceName string
	Known      func(ctx context.Context) ([]Hit, error)
	Lookup     func(ctx context.Context, key string) (Hit, error)
	Text       func(ctx context.Context, query Query) ([]Hit, error)
}

func (s IssueSource) Name() string { return cmpOr(s.SourceName, "jira") }
func (IssueSource) Kind() Kind     { return KindIssue }
func (s IssueSource) Ranked() bool { return s.Text != nil }

// Search answers the live lookup first (Known when the host knows the key too; a failed read is the hit's Error),
// then every known issue whose key or title holds the text, those Text finds coming before the titles.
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
	matching := func(value func(Hit) string) {
		for _, hit := range known {
			if Matches(query.Text, value(hit)) {
				hit.Known = true
				hits = append(hits, hit)
			}
		}
	}
	matching(func(hit Hit) string { return hit.ID })
	var degraded *Degraded
	if s.Text != nil {
		found, err := s.Text(ctx, query)
		if err != nil && !errors.As(err, &degraded) {
			return nil, err
		}
		for _, hit := range found {
			hit.Known = true
			hits = append(hits, hit)
		}
	}
	matching(func(hit Hit) string { return hit.Title })
	if degraded != nil {
		return uniqueHits(hits), degraded
	}
	return uniqueHits(hits), nil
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
