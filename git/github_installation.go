package git

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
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

	mu     sync.Mutex
	tokens map[githubInstallationScope]githubInstallationToken
}

type githubInstallationScope struct {
	repositoryID   int64
	readPermission string
}

type githubInstallationTokenRequest struct {
	RepositoryIDs []int64           `json:"repository_ids,omitempty"`
	Permissions   map[string]string `json:"permissions,omitempty"`
}

type githubInstallationToken struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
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
		tokens:        make(map[githubInstallationScope]githubInstallationToken),
	}
	options.Client.TokenSource = installation.metadataToken
	installation.metadata, err = newRESTClient(options)
	if err != nil {
		return nil, err
	}
	return installation, nil
}

func (i *githubInstallation) metadataToken(ctx context.Context) (string, error) {
	return i.token(ctx, githubInstallationScope{readPermission: "metadata"})
}

func (i *githubInstallation) repositoryToken(ctx context.Context, repo RepoURL, readOnly bool) (string, error) {
	id, err := i.repositoryID(ctx, repo.Owner, repo.Name)
	if err != nil {
		return "", err
	}
	scope := githubInstallationScope{repositoryID: id}
	if readOnly {
		scope.readPermission = "contents"
	}
	return i.token(ctx, scope)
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
		return i.token(ctx, githubInstallationScope{repositoryID: id})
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

func (i *githubInstallation) token(ctx context.Context, scope githubInstallationScope) (string, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if cached := i.tokens[scope]; time.Until(cached.ExpiresAt) > installationTokenRefreshMargin {
		return cached.Token, nil
	}
	request := githubInstallationTokenRequest{}
	if scope.repositoryID > 0 {
		request.RepositoryIDs = []int64{scope.repositoryID}
	} else if scope.readPermission != "metadata" {
		return "", fmt.Errorf("GitHub App operation token requires a repository ID")
	}
	if scope.readPermission != "" {
		request.Permissions = map[string]string{scope.readPermission: "read"}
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
	for scope, cached := range i.tokens {
		if !cached.ExpiresAt.After(now) {
			delete(i.tokens, scope)
		}
	}
	i.tokens[scope] = minted
	return minted.Token, nil
}
