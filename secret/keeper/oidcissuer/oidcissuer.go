// Package oidcissuer gets tokens from any OpenID Connect provider, as a client of
// it or in exchange for another token.
package oidcissuer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/flanksource/commons-db/secret/keeper"
)

const (
	assertionType = "urn:ietf:params:oauth:client-assertion-type:jwt-bearer"
	exchangeGrant = "urn:ietf:params:oauth:grant-type:token-exchange"
	jwtType       = "urn:ietf:params:oauth:token-type:jwt"

	// assertionLifetime is that of what proves a client.
	assertionLifetime = time.Minute
	largestAnswer     = 1 << 20
)

// Options say which provider to ask, and as whom.
type Options struct {
	// Issuer is the provider's address, and the iss of its tokens.
	Issuer string
	// TokenURL is where it gives tokens. Without one, its configuration says so.
	TokenURL string

	ClientID string
	// ClientSecret or Assertion proves the client. Assertion signs private_key_jwt, so
	// its own issuer is ClientID, or is one that the provider trusts for the client.
	ClientSecret string
	Assertion    keeper.TokenIssuer

	// Exchange gives a token to trade for another (RFC 8693). Without it the token is
	// about the client itself.
	Exchange func(context.Context) (string, error)
	Scopes   []string

	// Client is one with a timeout of 30 seconds, unless it is given.
	Client *http.Client
	// Now is time.Now, but for tests.
	Now func() time.Time
}

// Issuer asks a provider for each token.
type Issuer struct{ options Options }

var _ keeper.TokenIssuer = (*Issuer)(nil)

// New checks the options, and asks nobody yet.
func New(options Options) (*Issuer, error) {
	if !secure(options.Issuer) || options.TokenURL != "" && !secure(options.TokenURL) {
		return nil, errors.New("oidc issuer: the issuer and its token URL are https addresses")
	}
	if options.ClientSecret != "" && options.Assertion != nil {
		return nil, errors.New("oidc issuer: give a client secret or an assertion, not both")
	}
	proof := options.ClientSecret != "" || options.Assertion != nil
	if proof && options.ClientID == "" {
		return nil, errors.New("oidc issuer: a client that proves itself needs an ID")
	}
	if !proof && options.Exchange == nil {
		return nil, errors.New("oidc issuer: it needs a client secret, an assertion, or a token to exchange")
	}
	if options.Client == nil {
		options.Client = &http.Client{Timeout: 30 * time.Second}
	}
	client := *options.Client
	// A redirect could take the secret somewhere else.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	options.Client = &client
	if options.Now == nil {
		options.Now = time.Now
	}
	return &Issuer{options: options}, nil
}

// secure reports whether a secret can be sent to an address: over https, or on this
// machine.
func secure(address string) bool {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return u.Scheme == "https" || u.Scheme == "http" && (u.Hostname() == "localhost" || ip != nil && ip.IsLoopback())
}

// Issue asks the provider for a token, and checks that it is what was asked for: a
// provider may take no notice of the audience. The provider decides who the token is
// about and what else it says.
func (i *Issuer) Issue(ctx context.Context, request keeper.TokenRequest) (*keeper.Token, error) {
	switch {
	case request.Audience == "":
		return nil, errors.New("oidc issuer: a token needs an audience")
	case request.Subject != "" || len(request.Claims) > 0:
		return nil, fmt.Errorf("oidc issuer: %s decides the subject and the claims of its tokens", i.options.Issuer)
	case request.Lifetime < 0:
		return nil, errors.New("oidc issuer: a lifetime is not negative")
	}
	address, err := i.tokenURL(ctx)
	if err != nil {
		return nil, err
	}
	answer, err := i.ask(ctx, address, request.Audience)
	if err != nil {
		return nil, err
	}
	expires, err := i.check(answer.Token, request)
	if err != nil {
		return nil, fmt.Errorf("oidc issuer: the token of %s: %w", i.options.Issuer, err)
	}
	return &keeper.Token{Value: answer.Token, ExpiresAt: expires}, nil
}

// AccessToken asks the provider for a token that it need not say anything about, not
// even whether it is a JWT, so that only its answer says how long it lasts. The
// audience can be empty, for a provider that decides it.
func (i *Issuer) AccessToken(ctx context.Context, audience string) (*keeper.Token, error) {
	address, err := i.tokenURL(ctx)
	if err != nil {
		return nil, err
	}
	answer, err := i.ask(ctx, address, audience)
	if err != nil {
		return nil, err
	}
	seconds, err := strconv.ParseInt(strings.Trim(string(answer.Lifetime), `"`), 10, 32)
	if err != nil || seconds <= 0 {
		return nil, fmt.Errorf("oidc issuer: %s does not say how long its access token lasts", i.options.Issuer)
	}
	return &keeper.Token{Value: answer.Token, ExpiresAt: i.options.Now().Add(time.Duration(seconds) * time.Second)}, nil
}

// tokenAnswer is what a provider gives.
type tokenAnswer struct {
	Token string `json:"access_token"`
	// Lifetime is in seconds. Some providers put the number in quotes.
	Lifetime json.RawMessage `json:"expires_in"`
}

func (i *Issuer) tokenURL(ctx context.Context) (string, error) {
	if i.options.TokenURL != "" {
		return i.options.TokenURL, nil
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(i.options.Issuer, "/")+"/.well-known/openid-configuration", nil)
	if err != nil {
		return "", err
	}
	var out struct {
		Issuer   string `json:"issuer"`
		TokenURL string `json:"token_endpoint"`
	}
	if err := i.send(request, &out); err != nil {
		return "", err
	}
	if out.Issuer != i.options.Issuer || !secure(out.TokenURL) {
		return "", fmt.Errorf("oidc issuer: the configuration of %s is of another issuer, or has no https token endpoint", i.options.Issuer)
	}
	return out.TokenURL, nil
}

func (i *Issuer) ask(ctx context.Context, address, audience string) (*tokenAnswer, error) {
	form := url.Values{"grant_type": {"client_credentials"}}
	if audience != "" {
		form.Set("audience", audience)
	}
	if len(i.options.Scopes) > 0 {
		form.Set("scope", strings.Join(i.options.Scopes, " "))
	}
	if i.options.Exchange != nil {
		subject, err := i.options.Exchange(ctx)
		if err != nil {
			return nil, fmt.Errorf("oidc issuer: the token to exchange: %w", err)
		}
		form.Set("grant_type", exchangeGrant)
		form.Set("subject_token", subject)
		form.Set("subject_token_type", jwtType)
	}
	if i.options.ClientSecret == "" && i.options.ClientID != "" {
		form.Set("client_id", i.options.ClientID)
	}
	if i.options.Assertion != nil {
		assertion, err := i.options.Assertion.Issue(ctx, keeper.TokenRequest{Subject: i.options.ClientID, Audience: address, Lifetime: assertionLifetime})
		if err != nil {
			return nil, fmt.Errorf("oidc issuer: prove client %s: %w", i.options.ClientID, err)
		}
		form.Set("client_assertion_type", assertionType)
		form.Set("client_assertion", assertion.Value)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, address, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if i.options.ClientSecret != "" {
		request.SetBasicAuth(url.QueryEscape(i.options.ClientID), url.QueryEscape(i.options.ClientSecret))
	}
	var out tokenAnswer
	if err := i.send(request, &out); err != nil {
		return nil, err
	}
	if out.Token == "" {
		return nil, fmt.Errorf("oidc issuer: %s gave no token", i.options.Issuer)
	}
	return &out, nil
}

// send has errors with nothing of the answer but its error code, since the rest can
// be a credential.
func (i *Issuer) send(request *http.Request, out any) error {
	request.Header.Set("Accept", "application/json")
	response, err := i.options.Client.Do(request)
	if err != nil {
		return fmt.Errorf("oidc issuer: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	answer, err := io.ReadAll(io.LimitReader(response.Body, largestAnswer))
	if err != nil {
		return fmt.Errorf("oidc issuer: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		var failed struct {
			Code string `json:"error"`
		}
		_ = json.Unmarshal(answer, &failed) // Without a code, the status has to do.
		return fmt.Errorf("oidc issuer: %s %s: status %d %s", request.Method, request.URL.Redacted(), response.StatusCode, failed.Code)
	}
	if err := json.Unmarshal(answer, out); err != nil {
		return fmt.Errorf("oidc issuer: the answer of %s is not JSON", request.URL.Redacted())
	}
	return nil
}

// check reads a token that came from the provider itself, over TLS, so it does not
// check the signature.
func (i *Issuer) check(value string, request keeper.TokenRequest) (time.Time, error) {
	var claims jwt.RegisteredClaims
	if _, _, err := jwt.NewParser().ParseUnverified(value, &claims); err != nil {
		return time.Time{}, errors.New("it is not a JWT, so it does not say who it is for")
	}
	left := time.Duration(0)
	if claims.ExpiresAt != nil {
		left = claims.ExpiresAt.Sub(i.options.Now())
	}
	switch {
	case claims.Issuer != i.options.Issuer:
		return time.Time{}, fmt.Errorf("it is of issuer %q", claims.Issuer)
	case !slices.Contains(claims.Audience, request.Audience):
		return time.Time{}, fmt.Errorf("it is for %q, and not for %q", []string(claims.Audience), request.Audience)
	case left <= 0:
		return time.Time{}, errors.New("it is over, or never ends")
	case request.Lifetime > 0 && left > request.Lifetime:
		return time.Time{}, fmt.Errorf("it lasts %s, and may last %s", left.Round(time.Second), request.Lifetime)
	}
	return claims.ExpiresAt.Time, nil
}
