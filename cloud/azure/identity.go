package azure

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	commonshttp "github.com/flanksource/commons/http"
	"github.com/flanksource/commons/http/middlewares/azuread"
	"golang.org/x/oauth2"

	"github.com/flanksource/commons-db/cloud/internal/endpoint"
)

// WorkloadIdentity signs in as an application or a managed identity with an OIDC
// token that a FederatedCredential of it trusts, so that no client secret has to be
// there. Unlike the one in commons, it takes the token from a function and not a
// file.
type WorkloadIdentity struct {
	TenantID string
	ClientID string
	// Assertion returns a token of the issuer. It is asked again each time an access
	// token is.
	Assertion func(context.Context) (string, error)
	// Authority is that of a sovereign cloud, and
	// https://login.microsoftonline.com when it is empty.
	Authority string
}

var _ azuread.Credential = WorkloadIdentity{}

// Token returns an access token for a scope.
func (w WorkloadIdentity) Token(ctx context.Context, scope string) (*oauth2.Token, error) {
	if w.TenantID == "" || w.ClientID == "" || w.Assertion == nil {
		return nil, errors.New("azure: a workload identity needs a tenant, a client and an assertion")
	}
	authority := strings.TrimRight(w.Authority, "/")
	if authority == "" {
		authority = azuread.DefaultAuthority
	}
	if !endpoint.SecureRoot(authority) {
		return nil, fmt.Errorf("azure: invalid authority %q: want an https URL", endpoint.Redact(w.Authority))
	}
	assertion, err := w.Assertion(ctx)
	if err != nil {
		return nil, fmt.Errorf("azure: getting an assertion: %w", err)
	}
	return signIn(ctx, authority+"/"+url.PathEscape(w.TenantID)+"/oauth2/v2.0/token", url.Values{
		"grant_type": {"client_credentials"}, "client_id": {w.ClientID}, "scope": {scope},
		"client_assertion_type": {"urn:ietf:params:oauth:client-assertion-type:jwt-bearer"}, "client_assertion": {assertion},
	})
}

func signIn(ctx context.Context, address string, form url.Values) (*oauth2.Token, error) {
	client := commonshttp.NewClient().RetryStrategy(commonshttp.RetryOnStatus(retryAttempts, retryDelay, 408, 429, 500, 502, 503, 504)).RedirectPolicy(0)
	if _, err := client.TLSConfig(commonshttp.TLSConfig{}); err != nil {
		return nil, fmt.Errorf("azure: configuring TLS: %w", err)
	}
	resp, err := client.R(ctx).Header("Content-Type", "application/x-www-form-urlencoded").Post(address, form.Encode())
	if err != nil {
		return nil, fmt.Errorf("azure: signing in: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		Seconds     int64  `json:"expires_in"`
		Code        string `json:"error"`
		Description string `json:"error_description"`
	}
	err = json.NewDecoder(resp.Body).Decode(&out)
	if !resp.IsOK() {
		return nil, &APIError{StatusCode: resp.StatusCode, Code: out.Code, Message: out.Description}
	}
	if err != nil || out.AccessToken == "" || out.Seconds <= 0 {
		return nil, errors.New("azure: signing in: the answer has no access token that expires")
	}
	return &oauth2.Token{AccessToken: out.AccessToken, TokenType: out.TokenType, Expiry: time.Now().Add(time.Duration(out.Seconds) * time.Second)}, nil
}

// Caller is who an access token is for.
type Caller struct {
	TenantID string `json:"tid"`
	// ObjectID is that of the person or service principal in the tenant, and what a
	// RoleAssignment's PrincipalID is.
	ObjectID string `json:"oid"`
	// ClientID is the application that signed in, for itself or for a person.
	ClientID string `json:"-"`
	// Username is empty for a service principal.
	Username string `json:"-"`
	// Application is true for a service principal or managed identity, and false for a
	// person.
	Application bool `json:"-"`
}

// GetCaller says who a credential signs in as. It takes the word of the token that
// it was just given, which proves nothing about a token from anybody else.
func GetCaller(ctx context.Context, credential azuread.Credential, scope string) (*Caller, error) {
	token, err := credential.Token(ctx, scope)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(token.AccessToken, ".")
	if len(parts) != 3 {
		return nil, errors.New("azure: the access token is not a JWT, and does not say who it is for")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, errors.New("azure: the access token is not a JWT, and does not say who it is for")
	}
	var claims struct {
		Caller
		Subject       string `json:"sub"`
		AppID         string `json:"appid"`
		AuthorizedApp string `json:"azp"`
		UPN           string `json:"upn"`
		Preferred     string `json:"preferred_username"`
		Kind          string `json:"idtyp"`
		// Delegated has scopes, which only a token for a person has.
		Delegated string `json:"scp"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil, fmt.Errorf("azure: decoding the claims of the access token: %w", err)
	}
	if claims.ObjectID == "" || claims.TenantID == "" {
		return nil, errors.New("azure: the access token does not say who it is for")
	}
	caller := claims.Caller
	// Tokens of version 1 have the first of each, and those of version 2 the second.
	caller.ClientID, caller.Username = cmp.Or(claims.AppID, claims.AuthorizedApp), cmp.Or(claims.UPN, claims.Preferred)
	switch {
	// Only an application is its own subject: a person has another one in each.
	case claims.Kind == "app", claims.Kind == "" && claims.Delegated == "" && claims.Subject == claims.ObjectID:
		caller.Application = true
	case claims.Kind == "" && claims.Delegated == "" && caller.Username == "":
		return nil, errors.New("azure: the access token does not say whether it is for a person or an application")
	}
	return &caller, nil
}
