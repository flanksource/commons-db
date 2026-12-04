package jira

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// Myself is the authenticated user's raw /myself document.
func (c *Client) Myself(ctx context.Context) (json.RawMessage, error) {
	var raw json.RawMessage
	if err := c.JSON(ctx, RequestOptions{Path: "/myself"}, &raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// Account is the authenticated user's account id, read once per client.
func (c *Client) Account(ctx context.Context) (string, error) {
	if c.account != "" {
		return c.account, nil
	}
	raw, err := c.Myself(ctx)
	if err != nil {
		return "", err
	}
	var identity struct {
		ID string `json:"accountId"`
	}
	if err := json.Unmarshal(raw, &identity); err != nil {
		return "", fmt.Errorf("decode Jira myself: %w", err)
	}
	if identity.ID == "" {
		return "", fmt.Errorf("jira myself response has no account ID")
	}
	c.account = identity.ID
	return c.account, nil
}

// GetIssueOptions selects an issue and the fields to return; "*all", Jira's
// own spelling of every field, is requested when Fields is empty.
type GetIssueOptions struct {
	Key    string
	Fields []string
}

// GetIssue is the raw issue document. It does not record the read in the
// user's recently viewed list.
func (c *Client) GetIssue(ctx context.Context, opts GetIssueOptions) (json.RawMessage, error) {
	if strings.TrimSpace(opts.Key) == "" {
		return nil, fmt.Errorf("jira issue key is required")
	}
	fields := opts.Fields
	if len(fields) == 0 {
		fields = []string{"*all"}
	}
	var raw json.RawMessage
	err := c.JSON(ctx, RequestOptions{
		Path:  "/issue/" + url.PathEscape(opts.Key),
		Query: url.Values{"fields": {strings.Join(fields, ",")}, "updateHistory": {"false"}},
	}, &raw)
	return raw, err
}

// RemoteLinks are the raw remote link documents of an issue.
func (c *Client) RemoteLinks(ctx context.Context, key string) ([]json.RawMessage, error) {
	if key == "" {
		return nil, fmt.Errorf("jira issue key is required")
	}
	var links []json.RawMessage
	if err := c.JSON(ctx, RequestOptions{Path: "/issue/" + url.PathEscape(key) + "/remotelink"}, &links); err != nil {
		return nil, err
	}
	if links == nil {
		return nil, fmt.Errorf("jira remote links response requires an array")
	}
	return links, nil
}

// FieldDefinition is one entry of Jira's field catalog.
type FieldDefinition struct {
	ID            string          `json:"id"`
	Name          string          `json:"name"`
	Schema        json.RawMessage `json:"schema,omitempty"`
	Required      *bool           `json:"required,omitempty"`
	Operations    []string        `json:"operations,omitempty"`
	AllowedValues json.RawMessage `json:"allowedValues,omitempty"`
}

// Fields is the site's field catalog: system fields and custom fields.
func (c *Client) Fields(ctx context.Context) ([]FieldDefinition, error) {
	var fields []FieldDefinition
	if err := c.JSON(ctx, RequestOptions{Path: "/field"}, &fields); err != nil {
		return nil, err
	}
	if fields == nil {
		return nil, fmt.Errorf("jira field response requires an array")
	}
	return fields, nil
}

// SearchOptions is one page of a JQL search. After is the NextPageToken of the
// previous page; Limit 0 leaves Jira's default page size.
type SearchOptions struct {
	JQL    string
	Fields []string
	Limit  int
	After  string
}

// SearchPage is one page of /search/jql: the raw issues and the continuation.
type SearchPage struct {
	Issues        []json.RawMessage `json:"issues"`
	NextPageToken string            `json:"nextPageToken"`
	// IsLast is nil when Jira did not say.
	IsLast *bool `json:"isLast"`
}

// SearchPage reads one page of a JQL search. Follow NextPageToken until IsLast.
func (c *Client) SearchPage(ctx context.Context, opts SearchOptions) (SearchPage, error) {
	if strings.TrimSpace(opts.JQL) == "" || opts.Limit < 0 {
		return SearchPage{}, fmt.Errorf("jira search requires JQL and a nonnegative limit")
	}
	body := struct {
		JQL           string   `json:"jql"`
		Fields        []string `json:"fields,omitempty"`
		MaxResults    int      `json:"maxResults,omitempty"`
		NextPageToken string   `json:"nextPageToken,omitempty"`
	}{opts.JQL, opts.Fields, opts.Limit, opts.After}
	var page SearchPage
	if err := c.JSON(ctx, RequestOptions{Method: http.MethodPost, Path: "/search/jql", Body: body}, &page); err != nil {
		return SearchPage{}, err
	}
	if page.Issues == nil {
		return SearchPage{}, fmt.Errorf("jira search response has no issues array")
	}
	return page, nil
}
