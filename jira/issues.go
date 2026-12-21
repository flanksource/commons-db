package jira

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
)

// CreatedIssue is what Jira returns for a created issue.
type CreatedIssue struct {
	ID   string `json:"id"`
	Key  string `json:"key"`
	Self string `json:"self"`
}

// CreateIssue creates an issue from its fields, in the REST API's create shape
// (project, issuetype, summary, an Atlassian Document Format description, ...).
func (c *Client) CreateIssue(ctx context.Context, fields map[string]any) (CreatedIssue, error) {
	if len(fields) == 0 {
		return CreatedIssue{}, fmt.Errorf("jira issue fields are required")
	}
	var created CreatedIssue
	err := c.JSON(ctx, RequestOptions{
		Method: http.MethodPost,
		Path:   "/issue",
		Body: struct {
			Fields map[string]any `json:"fields"`
		}{fields},
	}, &created)
	if err != nil {
		return CreatedIssue{}, err
	}
	if created.Key == "" {
		return CreatedIssue{}, fmt.Errorf("jira create issue response has no issue key")
	}
	return created, nil
}

// UpdateIssue sets the given fields of an issue, in the same shape as CreateIssue.
func (c *Client) UpdateIssue(ctx context.Context, key string, fields map[string]any) error {
	if key == "" {
		return fmt.Errorf("jira issue key is required")
	}
	if len(fields) == 0 {
		return fmt.Errorf("jira issue fields are required")
	}
	return c.JSON(ctx, RequestOptions{
		Method: http.MethodPut,
		Path:   "/issue/" + url.PathEscape(key),
		Body: struct {
			Fields map[string]any `json:"fields"`
		}{fields},
	}, nil)
}
