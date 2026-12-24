package git

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/flanksource/commons-db/models"
)

// InstallationTokenOptions narrow a GitHub App installation token. An empty
// field keeps everything the installation has.
type InstallationTokenOptions struct {
	// Repositories are names within the installation's account.
	Repositories []string `json:"repositories,omitempty"`
	// Permissions are access levels by permission: {"contents": "read"}.
	Permissions map[string]string `json:"permissions,omitempty"`
}

// InstallationToken is a GitHub App installation token of its own, shared with
// nothing else, so revoking it affects no other user of the connection.
type InstallationToken struct {
	Token     string
	ExpiresAt time.Time

	revoke func(ctx context.Context) error
}

// Revoke makes the token stop working at once.
func (t *InstallationToken) Revoke(ctx context.Context) error { return t.revoke(ctx) }

// NewInstallationToken mints a token for the GitHub App conn, a hydrated github
// connection, holds the private key of. GitHub gives it one hour.
func NewInstallationToken(ctx context.Context, conn models.Connection, options InstallationTokenOptions) (*InstallationToken, error) {
	if conn.Type != models.ConnectionTypeGithub || conn.Properties["authType"] != "github-app" {
		return nil, fmt.Errorf("connection %q is not a GitHub App, which is what can mint a token", conn.Name)
	}
	scope, err := ScopeOf(conn)
	if err != nil {
		return nil, err
	}
	api := restClientOptions{Provider: conn.Type, BaseURL: scope.API.String(), TLS: TLS{InsecureSkipVerify: conn.InsecureTLS}}
	installation, err := newGitHubInstallation(conn, api)
	if err != nil {
		return nil, err
	}
	var minted githubInstallationToken
	path := fmt.Sprintf("/app/installations/%d/access_tokens", installation.id)
	if _, err := installation.api.do(ctx, restRequest{Method: http.MethodPost, Endpoint: installation.api.endpoint(path, nil), Body: options, Out: &minted}); err != nil {
		return nil, fmt.Errorf("mint token for GitHub App installation %d: %w", installation.id, err)
	}
	if strings.TrimSpace(minted.Token) == "" {
		return nil, fmt.Errorf("GitHub App installation %d returned an empty token", installation.id)
	}
	return &InstallationToken{Token: minted.Token, ExpiresAt: minted.ExpiresAt, revoke: func(ctx context.Context) error {
		api.Authorization = "Bearer " + minted.Token
		client, err := newRESTClient(api)
		if err != nil {
			return err
		}
		_, err = client.do(ctx, restRequest{Method: http.MethodDelete, Endpoint: client.endpoint("/installation/token", nil)})
		return err
	}}, nil
}
