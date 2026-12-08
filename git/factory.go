package git

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/git/readcache"
	"github.com/flanksource/commons-db/models"
	commonshttp "github.com/flanksource/commons/http"
)

// Client is a git connection: its provider API and the credentials for its
// repositories.
type Client struct {
	Type     string
	Provider Provider
	Auth     Auth

	scope             ConnectionScope
	readCache         *readcache.Cache
	securityNamespace string
	defensive         bool
}

// ClientOptions shares transport connections while keeping middleware per client.
type ClientOptions struct {
	TransportPool     *commonshttp.TransportPool
	SecurityNamespace string
	ReadCache         *readcache.Cache
	// Defensive limits the client to public addresses with TLS verified, for a connection
	// someone other than the operator supplied: provider API calls go through commons
	// http.Defensive, and git refuses a remote that is not https or ssh or whose host is not
	// public (see defensiveRemote).
	Defensive bool
	// TokenSource, when set, is asked for an OAuth access token on every provider API call,
	// which authenticates as a bearer token in place of the connection's password: an az CLI
	// login, whose token expires and is refreshed, needs no personal access token. git commands
	// carry no credentials from it.
	TokenSource func(context.Context) (string, error)
}

// FromConnection builds a Client from a hydrated connection (URL, username,
// password and certificate already resolved). Type git uses
// Username/Password, with Certificate as the SSH private key, and its URL is
// the repository. Hosted providers use Password as an access token and URL as
// the API endpoint. GitHub also supports minting installation tokens from a
// GitHub App private key in Certificate.
func FromConnection(ctx dbcontext.Context, conn models.Connection, options ...ClientOptions) (*Client, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(options) > 1 {
		return nil, fmt.Errorf("git client accepts one options value")
	}
	clientOptions := ClientOptions{}
	if len(options) == 1 {
		clientOptions = options[0]
	}
	encoded, err := json.Marshal(conn)
	if err != nil {
		return nil, fmt.Errorf("encode git connection identity: %w", err)
	}
	clientOptions.SecurityNamespace += fmt.Sprintf("\x00%x", sha256.Sum256(encoded))
	scope, err := ScopeOf(conn)
	if err != nil {
		return nil, err
	}
	if clientOptions.Defensive && conn.InsecureTLS {
		return nil, fmt.Errorf("connection %q skips TLS verification, which a defensive client refuses", conn.Name)
	}
	tls := TLS{InsecureSkipVerify: conn.InsecureTLS}
	if conn.Type == models.ConnectionTypeGit {
		client, err := gitClient(conn, scope, tls)
		if err == nil {
			client.readCache, client.securityNamespace, client.defensive = clientOptions.ReadCache, clientOptions.SecurityNamespace, clientOptions.Defensive
		}
		return client, err
	}
	return providerClient(conn, scope, tls, clientOptions)
}

func gitClient(conn models.Connection, scope ConnectionScope, tls TLS) (*Client, error) {
	auth := Auth{Username: conn.Username, Password: conn.Password, PrivateKey: conn.Certificate, TLS: tls}
	repo, err := NewRepository(RepositoryOptions{URL: conn.URL, Auth: auth, ProviderType: models.ConnectionTypeGit})
	if err != nil {
		return nil, fmt.Errorf("git connection %q: %w", conn.Name, err)
	}
	return &Client{Type: conn.Type, Provider: &genericProvider{repo: repo}, Auth: auth, scope: scope}, nil
}

func providerClient(conn models.Connection, scope ConnectionScope, tls TLS, options ClientOptions) (*Client, error) {
	auth := Auth{Username: conn.Username, Token: conn.Password, TLS: tls}
	apiOptions := restClientOptions{Provider: conn.Type, BaseURL: scope.API.String(), TLS: tls, Client: options}
	if conn.Type == models.ConnectionTypeGithub {
		switch conn.Properties["authType"] {
		case "", "token":
		case "github-app":
			if options.TokenSource != nil {
				return nil, fmt.Errorf("GitHub App authentication cannot use a separate token source")
			}
			installation, err := newGitHubInstallation(conn, apiOptions)
			if err != nil {
				return nil, err
			}
			auth = Auth{TLS: tls, installation: installation}
			apiOptions.Installation = installation
		default:
			return nil, fmt.Errorf("unsupported GitHub authentication type %q", conn.Properties["authType"])
		}
	}
	switch {
	case apiOptions.Client.TokenSource != nil || apiOptions.Installation != nil:
	case strings.TrimSpace(conn.Password) == "":
		return nil, fmt.Errorf("%s access token is required", conn.Type)
	case conn.Type == models.ConnectionTypeAzureDevops:
		apiOptions.Authorization = "Basic " + base64.StdEncoding.EncodeToString([]byte(":"+conn.Password))
	default:
		apiOptions.Authorization = "Bearer " + conn.Password
	}
	api, err := newRESTClient(apiOptions)
	if err != nil {
		return nil, err
	}
	client := &Client{Type: conn.Type, Auth: auth, scope: scope, defensive: options.Defensive}
	client.readCache, client.securityNamespace = options.ReadCache, options.SecurityNamespace
	switch conn.Type {
	case models.ConnectionTypeGithub:
		client.Provider = &githubProvider{api: api, namespace: scope.Namespace, installation: auth.installation != nil}
	case models.ConnectionTypeGitlab:
		client.Provider = &gitlabProvider{api: api, namespace: scope.Namespace}
	default:
		client.Provider = &azureProvider{api: api, project: scope.Namespace}
	}
	return client, nil
}

// Scope is what the connection may open (ScopeOf).
func (c *Client) Scope() ConnectionScope { return c.scope }

func (c *Client) CacheKey() string {
	identity, err := json.Marshal(struct {
		Type                         string
		Auth                         Auth
		URL                          *url.URL
		Namespace, SecurityNamespace string
	}{c.Type, c.Auth, c.scope.API, c.scope.Namespace, c.securityNamespace})
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(identity))
}

// Repository opens rawURL with the connection's credentials and provider,
// refusing a repository outside the connection's host and organization.
func (c *Client) Repository(rawURL string) (*Repository, error) {
	repo, err := NewRepository(RepositoryOptions{URL: rawURL, Auth: c.Auth, Provider: c.Provider})
	if err != nil {
		return nil, err
	}
	if err := c.scope.Owns(repo.URL); err != nil {
		return nil, fmt.Errorf("repository %s: %w", repo.URL.Redacted(), err)
	}
	repo.ReadCache, repo.SecurityNamespace, repo.defensive = c.readCache, c.securityNamespace, c.defensive
	return repo, nil
}
