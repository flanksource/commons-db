package gcp

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google/externalaccount"

	"github.com/flanksource/commons-db/cloud/internal/endpoint"
)

const (
	stsTokenURL    = "https://sts.googleapis.com/v1/token"
	credentialsURL = "https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/"
	tokenInfoURL   = "https://oauth2.googleapis.com/tokeninfo"

	// exchangeTimeout is for each of the requests that make a token.
	exchangeTimeout = 30 * time.Second
)

// WorkloadIdentityOptions say what to trade an OIDC token for.
type WorkloadIdentityOptions struct {
	// Provider is the resource name of a WorkloadIdentityProvider, with the project's
	// number and not its ID.
	Provider string
	// Token returns a token of the provider's issuer. It is asked again each time an
	// access token is.
	Token func(context.Context) (string, error)
	// ServiceAccount is the email of the account to act as. Without one, access
	// tokens are for the outside identity itself, which not every API takes.
	ServiceAccount string
	Scopes         []string
	// Lifetime is that of a service account's tokens, and an hour when it is zero.
	Lifetime time.Duration
	// STSEndpoint and CredentialsEndpoint override Google's, by their whole URL.
	STSEndpoint, CredentialsEndpoint string
}

type subjectToken func(context.Context) (string, error)

func (t subjectToken) SubjectToken(ctx context.Context, _ externalaccount.SupplierOptions) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, exchangeTimeout)
	defer cancel()
	return t(ctx)
}

// WorkloadIdentityTokenSource gives access tokens in exchange for OIDC tokens, so
// that no service account key has to be there. The source outlives ctx's
// cancellation.
func WorkloadIdentityTokenSource(ctx context.Context, options WorkloadIdentityOptions) (oauth2.TokenSource, error) {
	if !providerName.MatchString(options.Provider) {
		return nil, fmt.Errorf("gcp: invalid workload identity provider name %q", options.Provider)
	}
	if options.Token == nil || len(options.Scopes) == 0 {
		return nil, errors.New("gcp: workload identity needs a token and scopes")
	}
	for _, address := range []string{options.STSEndpoint, options.CredentialsEndpoint} {
		if address != "" && !endpoint.Secure(address) {
			return nil, fmt.Errorf("gcp: invalid workload identity endpoint %q: want an https URL", endpoint.Redact(address))
		}
	}
	config := externalaccount.Config{
		Audience: "//iam.googleapis.com/" + options.Provider, SubjectTokenType: "urn:ietf:params:oauth:token-type:jwt",
		TokenURL: options.STSEndpoint, SubjectTokenSupplier: subjectToken(options.Token), Scopes: options.Scopes,
	}
	if config.TokenURL == "" {
		config.TokenURL = stsTokenURL
	}
	if options.ServiceAccount != "" {
		if !accountName.MatchString("projects/-/serviceAccounts/" + options.ServiceAccount) {
			return nil, fmt.Errorf("gcp: invalid service account email %q", options.ServiceAccount)
		}
		config.ServiceAccountImpersonationURL = options.CredentialsEndpoint
		if config.ServiceAccountImpersonationURL == "" {
			config.ServiceAccountImpersonationURL = credentialsURL + options.ServiceAccount + ":generateAccessToken"
		}
		config.ServiceAccountImpersonationLifetimeSeconds = int(options.Lifetime.Seconds())
	}
	client := http.Client{Timeout: exchangeTimeout}
	if own, ok := ctx.Value(oauth2.HTTPClient).(*http.Client); ok && own != nil {
		client = *own
		if client.Timeout <= 0 || client.Timeout > exchangeTimeout {
			client.Timeout = exchangeTimeout
		}
	}
	client.CheckRedirect = endpoint.NoRedirect
	source, err := externalaccount.NewTokenSource(context.WithValue(context.WithoutCancel(ctx), oauth2.HTTPClient, &client), config)
	if err != nil {
		return nil, fmt.Errorf("gcp: workload identity: %w", err)
	}
	return source, nil
}

// Caller is who an access token is for.
type Caller struct {
	Email string
	// Subject is the unique ID of the person or service account. It is empty when a
	// service account acts for a person, where Google only gives the email.
	Subject string
	// Scope has the token's scopes, with spaces between them.
	Scope string
}

// ServiceAccount reports whether the caller is one, and not a person.
func (c Caller) ServiceAccount() bool { return strings.HasSuffix(c.Email, ".gserviceaccount.com") }

// GetCaller asks Google who the tokens of a source are for. They need
// ScopeUserEmail: without it Google does not say, not even whether it is a person,
// and that is an error. So is an outside identity that acts as no service account.
// Endpoint of options overrides https://oauth2.googleapis.com/tokeninfo.
func GetCaller(ctx context.Context, options Options) (*Caller, error) {
	if options.TokenSource == nil {
		return nil, errors.New("gcp: to say who the caller is, a token source is required")
	}
	if options.Endpoint != "" && !endpoint.Secure(options.Endpoint) {
		return nil, fmt.Errorf("gcp: invalid endpoint %q: want an https URL", endpoint.Redact(options.Endpoint))
	}
	token, err := options.TokenSource.Token()
	if err != nil {
		return nil, fmt.Errorf("gcp: getting a token: %w", err)
	}
	address := options.Endpoint
	if address == "" {
		address = tokenInfoURL
	}
	// The token is the question, and goes in the body, where nobody logs it.
	client, err := newHTTPClient(Options{SkipTLSVerify: options.SkipTLSVerify})
	if err != nil {
		return nil, err
	}
	client.RedirectPolicy(0)
	var out struct {
		Email string `json:"email"`
		// Subject is only there for a person, and AuthorizedParty is the unique ID of a
		// service account.
		Subject         string `json:"sub"`
		AuthorizedParty string `json:"azp"`
		Scope           string `json:"scope"`
	}
	err = (&api{http: client}).do(ctx, call{Method: http.MethodPost, URL: address, Out: &out,
		Headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, Body: url.Values{"access_token": {token.AccessToken}}.Encode()})
	if err != nil {
		return nil, err
	}
	if out.Email == "" {
		return nil, fmt.Errorf("gcp: the token does not say who it is for: it needs the scope %s", ScopeUserEmail)
	}
	caller := &Caller{Email: out.Email, Subject: out.Subject, Scope: out.Scope}
	if caller.ServiceAccount() {
		caller.Subject = cmp.Or(out.Subject, out.AuthorizedParty)
	}
	return caller, nil
}
