package jira

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
)

const commentPageSize = 100

// Comments reads every raw comment of an issue, following Jira's offset paging.
func (c *Client) Comments(ctx context.Context, key string) ([]json.RawMessage, error) {
	if key == "" {
		return nil, fmt.Errorf("jira issue key is required")
	}
	comments := make([]json.RawMessage, 0)
	for start := 0; ; {
		var page struct {
			Total    *int               `json:"total"`
			Comments *[]json.RawMessage `json:"comments"`
		}
		err := c.JSON(ctx, RequestOptions{
			Path:  "/issue/" + url.PathEscape(key) + "/comment",
			Query: url.Values{"startAt": {strconv.Itoa(start)}, "maxResults": {strconv.Itoa(commentPageSize)}},
		}, &page)
		if err != nil {
			return nil, err
		}
		if page.Total == nil || page.Comments == nil || *page.Total < 0 {
			return nil, fmt.Errorf("jira comments response requires total and comments")
		}
		comments = append(comments, *page.Comments...)
		start += len(*page.Comments)
		if start >= *page.Total {
			return comments, nil
		}
		if len(*page.Comments) == 0 {
			return nil, fmt.Errorf("jira comments pagination stopped at %d of %d", start, *page.Total)
		}
	}
}

// CreateComment posts body, an Atlassian Document Format document, as a
// comment and returns the raw created comment.
func (c *Client) CreateComment(ctx context.Context, key string, body any) (json.RawMessage, error) {
	if key == "" {
		return nil, fmt.Errorf("jira issue key is required")
	}
	var raw json.RawMessage
	err := c.JSON(ctx, RequestOptions{
		Method: http.MethodPost,
		Path:   "/issue/" + url.PathEscape(key) + "/comment",
		Body: struct {
			Body any `json:"body"`
		}{body},
	}, &raw)
	return raw, err
}
