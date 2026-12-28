package cloudflare

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"
)

// Permission is what a token can be allowed, such as "DNS Write".
type Permission struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Scopes are the kinds of resources that it is for.
	Scopes []string `json:"scopes"`
}

// ListPermissions lists what the tokens of the account can be allowed.
func (c *Client) ListPermissions(ctx context.Context) ([]Permission, error) {
	var out []Permission
	return out, c.do(ctx, http.MethodGet, c.tokens()+"/permission_groups", nil, &out)
}

// Resource is what a Grant is for. Make one with OnAccount or OnZone.
type Resource string

// OnAccount is a whole account.
func OnAccount(accountID string) Resource { return Resource("com.cloudflare.api.account." + accountID) }

// OnZone is one zone, and nothing else of its account.
func OnZone(zoneID string) Resource { return Resource("com.cloudflare.api.account.zone." + zoneID) }

// Grant allows a token permissions, by their IDs, on a resource.
type Grant struct {
	Permissions []string
	Resource    Resource
}

// TokenRequest is a token to create.
type TokenRequest struct {
	Name string
	// Expires is required: a token without an end is easily forgotten.
	Expires time.Time
	Grants  []Grant
}

func (r TokenRequest) validate() error {
	if r.Name == "" || r.Expires.IsZero() || len(r.Grants) == 0 {
		return errors.New("cloudflare: a token needs a name, an end and a grant")
	}
	for _, grant := range r.Grants {
		if len(grant.Permissions) == 0 || grant.Resource == "" {
			return errors.New("cloudflare: a grant needs a permission and a resource")
		}
	}
	return nil
}

// Token is an API token that belongs to the account.
type Token struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
	// Value is there only when the token was just created.
	Value string `json:"value"`
}

// CreateToken creates a token. It is not repeated when it is unknown whether there
// is one now.
func (c *Client) CreateToken(ctx context.Context, request TokenRequest) (*Token, error) {
	if err := request.validate(); err != nil {
		return nil, err
	}
	policies := make([]map[string]any, len(request.Grants))
	for i, grant := range request.Grants {
		groups := make([]map[string]string, len(grant.Permissions))
		for j, id := range grant.Permissions {
			groups[j] = map[string]string{"id": id}
		}
		policies[i] = map[string]any{"effect": "allow", "permission_groups": groups, "resources": map[Resource]string{grant.Resource: "*"}}
	}
	in := map[string]any{"name": request.Name, "expires_on": request.Expires.UTC().Format(time.RFC3339), "policies": policies}
	var out Token
	if err := c.do(ctx, http.MethodPost, c.tokens(), in, &out); err != nil {
		return nil, err
	}
	if out.ID == "" || out.Value == "" {
		return nil, errors.New("cloudflare: the answer has no token, and there may be one now")
	}
	return &out, nil
}

// DeleteToken deletes a token of the account, which then works nowhere.
func (c *Client) DeleteToken(ctx context.Context, id string) error {
	if id == "" {
		return errors.New("cloudflare: deleting a token needs its ID")
	}
	return c.do(ctx, http.MethodDelete, c.tokens()+"/"+url.PathEscape(id), nil, nil)
}

// VerifyToken is the token of the account that this client itself uses. Its status
// is active if it works. A new one can take some seconds.
func (c *Client) VerifyToken(ctx context.Context) (*Token, error) {
	var out Token
	if err := c.do(ctx, http.MethodGet, c.tokens()+"/verify", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) tokens() string { return c.account + "/tokens" }
