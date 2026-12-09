package git

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/flanksource/commons-db/git/readcache"
	"github.com/flanksource/commons-db/models"
	"github.com/golang-jwt/jwt/v5"
)

const installationTokenRefreshMargin = 5 * time.Minute
const installationRepositoryIDRetention = time.Minute

type githubInstallation struct {
	api           *restClient
	metadata      *restClient
	repositoryIDs readcache.Cache
	id            int64

	mu sync.Mutex
	// tokens caches minted tokens by their JSON-encoded request.
	tokens map[string]githubInstallationToken
}

type githubInstallationTokenRequest struct {
	Repositories  []string          `json:"repositories,omitempty"`
	RepositoryIDs []int64           `json:"repository_ids,omitempty"`
	Permissions   map[string]string `json:"permissions,omitempty"`
}

type githubInstallationToken struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

// GitHubAppTokenScope limits the installation tokens a GitHubAppTokenSource
// mints. Repositories are names without the owner; RepositoryIDs are numeric
// IDs. Permissions maps a GitHub App permission, such as "contents", to
// "read" or "write". An empty field leaves that limit to the installation's
// grant, so the zero scope mints tokens with the installation's full access.
type GitHubAppTokenScope struct {
	Repositories  []string
	RepositoryIDs []int64
	Permissions   map[string]string
}

// GitHubAppTokenSource returns a token source for a hydrated github
// connection with properties.authType github-app. Each call returns a current
// installation token limited to scope, minting one only when the cached token
// expires within five minutes. It is safe for concurrent use, and its result
// has the type of ClientOptions.TokenSource.
func GitHubAppTokenSource(conn models.Connection, scope GitHubAppTokenScope) (func(context.Context) (string, error), error) {
	if conn.Type != models.ConnectionTypeGithub || conn.Properties["authType"] != "github-app" {
		return nil, fmt.Errorf("connection %q is not a GitHub App connection", conn.Name)
	}
	request := githubInstallationTokenRequest{
		Repositories:  slices.Sorted(slices.Values(scope.Repositories)),
		RepositoryIDs: slices.Sorted(slices.Values(scope.RepositoryIDs)),
	}
	for _, name := range request.Repositories {
		if name == "" || strings.ContainsAny(name, "/\\") {
			return nil, fmt.Errorf("GitHub App token scope repository %q must be a repository name without its owner", name)
		}
	}
	for _, id := range request.RepositoryIDs {
		if id <= 0 {
			return nil, fmt.Errorf("GitHub App token scope repository ID %d must be positive", id)
		}
	}
	if len(scope.Permissions) > 0 {
		request.Permissions = make(map[string]string, len(scope.Permissions))
		for permission, access := range scope.Permissions {
			if permission == "" || access == "" {
				return nil, fmt.Errorf("GitHub App token scope permission %q needs a name and an access level", permission)
			}
			request.Permissions[permission] = access
		}
	}
	connScope, err := ScopeOf(conn)
	if err != nil {
		return nil, err
	}
	installation, err := newGitHubInstallation(conn, restClientOptions{
		Provider: conn.Type, BaseURL: connScope.API.String(), TLS: TLS{InsecureSkipVerify: conn.InsecureTLS},
	})
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context) (string, error) { return installation.token(ctx, request) }, nil
}

func newGitHubInstallation(conn models.Connection, options restClientOptions) (*githubInstallation, error) {
	appID, err := strconv.ParseInt(conn.Properties["appID"], 10, 64)
	if err != nil || appID <= 0 {
		return nil, fmt.Errorf("GitHub App ID must be a positive integer")
	}
	installationID, err := strconv.ParseInt(conn.Properties["installationID"], 10, 64)
	if err != nil || installationID <= 0 {
		return nil, fmt.Errorf("GitHub App installation ID must be a positive integer")
	}
	key, err := jwt.ParseRSAPrivateKeyFromPEM([]byte(conn.Certificate))
	if err != nil {
		return nil, fmt.Errorf("parse GitHub App private key: %w", err)
	}
	options.Client.TokenSource = func(context.Context) (string, error) {
		now := time.Now()
		return jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.RegisteredClaims{
			Issuer:    strconv.FormatInt(appID, 10),
			IssuedAt:  jwt.NewNumericDate(now.Add(-time.Minute)),
			ExpiresAt: jwt.NewNumericDate(now.Add(9 * time.Minute)),
		}).SignedString(key)
	}
	api, err := newRESTClient(options)
	if err != nil {
		return nil, err
	}
	installation := &githubInstallation{
		api: api, id: installationID,
		repositoryIDs: readcache.Cache{Store: &readcache.Memory{}},
		tokens:        make(map[string]githubInstallationToken),
	}
	options.Client.TokenSource = installation.metadataToken
	installation.metadata, err = newRESTClient(options)
	if err != nil {
		return nil, err
	}
	return installation, nil
}

func (i *githubInstallation) metadataToken(ctx context.Context) (string, error) {
	return i.token(ctx, githubInstallationTokenRequest{Permissions: map[string]string{"metadata": "read"}})
}

func (i *githubInstallation) repositoryToken(ctx context.Context, repo RepoURL, readOnly bool) (string, error) {
	id, err := i.repositoryID(ctx, repo.Owner, repo.Name)
	if err != nil {
		return "", err
	}
	request := githubInstallationTokenRequest{RepositoryIDs: []int64{id}}
	if readOnly {
		request.Permissions = map[string]string{"contents": "read"}
	}
	return i.token(ctx, request)
}

func (i *githubInstallation) apiToken(ctx context.Context, target *url.URL) (string, error) {
	path, ok := strings.CutPrefix(target.EscapedPath(), i.api.base.EscapedPath())
	if !ok || !strings.HasPrefix(path, "/") {
		return "", fmt.Errorf("GitHub App API request is outside the configured API base")
	}
	if path == "/installation/repositories" {
		return i.metadataToken(ctx)
	}
	parts := strings.SplitN(strings.TrimPrefix(path, "/"), "/", 4)
	if len(parts) >= 3 && parts[0] == "repos" {
		owner, err := url.PathUnescape(parts[1])
		if err != nil {
			return "", err
		}
		name, err := url.PathUnescape(parts[2])
		if err != nil {
			return "", err
		}
		return i.repositoryToken(ctx, RepoURL{Owner: owner, Name: name}, false)
	}
	// GitHub can use repository IDs in pagination links.
	if len(parts) >= 2 && parts[0] == "repositories" {
		id, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || id <= 0 {
			return "", fmt.Errorf("GitHub App API request has an invalid repository ID")
		}
		return i.token(ctx, githubInstallationTokenRequest{RepositoryIDs: []int64{id}})
	}
	return "", fmt.Errorf("GitHub App API request does not identify a repository")
}

func (i *githubInstallation) repositoryID(ctx context.Context, owner, name string) (int64, error) {
	if owner == "" || name == "" || strings.ContainsAny(owner+name, "/\\") ||
		owner == "." || owner == ".." || name == "." || name == ".." {
		return 0, fmt.Errorf("GitHub App token requires a repository owner and name")
	}
	path := githubRepositoryPath(owner, name)
	id, err := i.repositoryIDs.Load(ctx, strings.ToLower(path), installationRepositoryIDRetention, func(ctx context.Context) ([]byte, error) {
		var repository githubRepo
		if _, err := i.metadata.do(ctx, restRequest{Method: http.MethodGet, Endpoint: i.metadata.endpoint(path, nil), Out: &repository}); err != nil {
			return nil, err
		}
		if repository.ID <= 0 {
			return nil, fmt.Errorf("GitHub did not return a repository ID for %s/%s", owner, name)
		}
		return strconv.AppendInt(nil, repository.ID, 10), nil
	})
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(string(id), 10, 64)
}

func (i *githubInstallation) token(ctx context.Context, request githubInstallationTokenRequest) (string, error) {
	encoded, err := json.Marshal(request)
	if err != nil {
		return "", err
	}
	key := string(encoded)
	i.mu.Lock()
	defer i.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if cached := i.tokens[key]; time.Until(cached.ExpiresAt) > installationTokenRefreshMargin {
		return cached.Token, nil
	}
	var minted githubInstallationToken
	path := fmt.Sprintf("/app/installations/%d/access_tokens", i.id)
	if _, err := i.api.do(ctx, restRequest{Method: http.MethodPost, Endpoint: i.api.endpoint(path, nil), Body: request, Out: &minted}); err != nil {
		return "", fmt.Errorf("mint token for GitHub App installation %d: %w", i.id, err)
	}
	now := time.Now()
	if strings.TrimSpace(minted.Token) == "" || !minted.ExpiresAt.After(now) {
		return "", fmt.Errorf("GitHub App installation %d returned an empty or expired token", i.id)
	}
	for key, cached := range i.tokens {
		if !cached.ExpiresAt.After(now) {
			delete(i.tokens, key)
		}
	}
	i.tokens[key] = minted
	return minted.Token, nil
}
