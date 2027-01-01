package git

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/flanksource/commons-db/models"
)

// GitHubDelivery is one attempt to deliver a webhook. Attempts at the same event
// share its GUID, the X-GitHub-Delivery header.
type GitHubDelivery struct {
	ID          int64     `json:"id"`
	GUID        string    `json:"guid"`
	DeliveredAt time.Time `json:"delivered_at"`
	StatusCode  int       `json:"status_code"`
	Event       string    `json:"event"`
}

// Succeeded reports whether the receiver accepted it.
func (d GitHubDelivery) Succeeded() bool { return d.StatusCode >= 200 && d.StatusCode < 300 }

// GitHubDeliveries are the webhook deliveries of a GitHub App.
type GitHubDeliveries struct{ api *restClient }

// NewGitHubDeliveries reads the deliveries of the App conn, a hydrated github
// connection, holds the private key of.
func NewGitHubDeliveries(conn models.Connection) (*GitHubDeliveries, error) {
	if conn.Type != models.ConnectionTypeGithub || conn.Properties["authType"] != "github-app" {
		return nil, fmt.Errorf("connection %q is not a GitHub App, which is what has webhook deliveries", conn.Name)
	}
	scope, err := ScopeOf(conn)
	if err != nil {
		return nil, err
	}
	installation, err := newGitHubInstallation(conn, restClientOptions{Provider: conn.Type, BaseURL: scope.API.String(), TLS: TLS{InsecureSkipVerify: conn.InsecureTLS}})
	if err != nil {
		return nil, err
	}
	return &GitHubDeliveries{api: installation.api}, nil
}

// List is the attempts made since since, newest first.
func (d *GitHubDeliveries) List(ctx context.Context, since time.Time) ([]GitHubDelivery, error) {
	var out []GitHubDelivery
	next := d.api.endpoint("/app/hook/deliveries", url.Values{"per_page": {"100"}})
	for next != "" {
		var page []GitHubDelivery
		headers, err := d.api.do(ctx, restRequest{Method: http.MethodGet, Endpoint: next, Out: &page})
		if err != nil {
			return nil, err
		}
		for _, delivery := range page {
			if delivery.DeliveredAt.Before(since) {
				return out, nil
			}
			out = append(out, delivery)
		}
		next = ""
		if match := linkNextPattern.FindStringSubmatch(headers.Get("Link")); match != nil {
			next = match[1]
		}
	}
	return out, nil
}

// Redeliver has GitHub make the delivery with id again.
func (d *GitHubDeliveries) Redeliver(ctx context.Context, id int64) error {
	_, err := d.api.do(ctx, restRequest{Method: http.MethodPost, Endpoint: d.api.endpoint(fmt.Sprintf("/app/hook/deliveries/%d/attempts", id), nil)})
	return err
}

// DecodeGitHubPullRequest reads a pull request as GitHub's API and webhooks
// encode it.
func DecodeGitHubPullRequest(data []byte) (PullRequest, error) {
	var pull githubPull
	if err := json.Unmarshal(data, &pull); err != nil {
		return PullRequest{}, fmt.Errorf("decode GitHub pull request: %w", err)
	}
	if pull.Number <= 0 {
		return PullRequest{}, fmt.Errorf("decode GitHub pull request: it has no number")
	}
	return pull.toPullRequest(), nil
}
