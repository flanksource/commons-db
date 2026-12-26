// Package cloudflare is a thin, SDK-free client for the parts of the Cloudflare
// API that installing a Worker takes: Workers, D1, Secrets Store and zones.
package cloudflare

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	commonshttp "github.com/flanksource/commons/http"
	"golang.org/x/oauth2"
)

const (
	defaultEndpoint = "https://api.cloudflare.com/client/v4"

	retryAttempts = 3
	retryDelay    = 500 * time.Millisecond
	maxErrorBody  = 64 << 10
	pageSize      = 50
	maxPages      = 100
)

// Options configures a Client.
type Options struct {
	AccountID string
	// Token is an API token.
	Token oauth2.TokenSource
	// Endpoint overrides https://api.cloudflare.com/client/v4.
	Endpoint string
	// SkipTLSVerify disables server certificate verification.
	SkipTLSVerify bool
}

// Client works in one account.
type Client struct {
	// repeatable retries every passing failure, and once only a request that was
	// turned away before anything happened.
	repeatable, once *commonshttp.Client
	base, account    string
}

// New builds a client.
func New(options Options) (*Client, error) {
	if options.AccountID == "" || options.Token == nil {
		return nil, errors.New("cloudflare: an account ID and an API token are required")
	}
	endpoint := options.Endpoint
	if endpoint == "" {
		endpoint = defaultEndpoint
	}
	if !secure(endpoint) {
		return nil, fmt.Errorf("cloudflare: invalid endpoint %q: want an https URL", endpoint)
	}
	build := func(retry commonshttp.RetryStrategy) (*commonshttp.Client, error) {
		client := commonshttp.NewClient().RetryStrategy(retry)
		if _, err := client.TLSConfig(commonshttp.TLSConfig{InsecureSkipVerify: options.SkipTLSVerify}); err != nil {
			return nil, fmt.Errorf("cloudflare: configuring TLS: %w", err)
		}
		return client.BearerToken(options.Token), nil
	}
	repeatable, err := build(commonshttp.RetryOnStatus(retryAttempts, retryDelay, 429, 500, 502, 503, 504))
	if err != nil {
		return nil, err
	}
	limited := commonshttp.RetryOnStatus(retryAttempts, retryDelay, http.StatusTooManyRequests)
	once, err := build(func(resp *commonshttp.Response, err error, attempt int) (bool, time.Duration) {
		if err != nil {
			return false, 0
		}
		return limited(resp, err, attempt)
	})
	if err != nil {
		return nil, err
	}
	base := strings.TrimRight(endpoint, "/")
	return &Client{repeatable: repeatable, once: once, base: base, account: "/accounts/" + url.PathEscape(options.AccountID)}, nil
}

// secure reports whether an endpoint can be sent a token: it is https, or on this
// machine.
func secure(endpoint string) bool {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return u.Scheme == "https" || u.Scheme == "http" && (u.Hostname() == "localhost" || ip != nil && ip.IsLoopback())
}

// APIError is a refusal by the Cloudflare API.
type APIError struct {
	StatusCode int
	// Code and Message are those of the first error in the answer.
	Code    int
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("cloudflare: HTTP %d, code %d: %s", e.StatusCode, e.Code, e.Message)
}

// IsNotFound reports whether err is a Cloudflare API 404.
func IsNotFound(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound
}

type envelope struct {
	Success bool `json:"success"`
	Errors  []struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"errors"`
	Result json.RawMessage `json:"result"`
}

// do sends a request for path, which is escaped, and decodes the result into out.
func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	client := c.repeatable
	if method == http.MethodPost {
		client = c.once
	}
	where, _, _ := strings.Cut(path, "?")
	request := client.R(ctx)
	if in != nil {
		request = request.Header("Content-Type", "application/json")
		if err := request.Body(in); err != nil {
			return fmt.Errorf("cloudflare: %s %s: encoding body: %w", method, where, err)
		}
	}
	resp, err := request.Do(method, c.base+path)
	if err != nil {
		return fmt.Errorf("cloudflare: %s %s: %w", method, where, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if !resp.IsOK() {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		return newAPIError(resp.StatusCode, raw)
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("cloudflare: %s %s: reading response: %w", method, where, err)
	}
	var answer envelope
	if err := json.Unmarshal(raw, &answer); err != nil {
		return fmt.Errorf("cloudflare: %s %s: decoding response: %w", method, where, err)
	}
	if !answer.Success {
		return newAPIError(resp.StatusCode, raw)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(answer.Result, out); err != nil {
		return fmt.Errorf("cloudflare: %s %s: decoding result: %w", method, where, err)
	}
	return nil
}

func newAPIError(status int, raw []byte) *APIError {
	apiErr := &APIError{StatusCode: status}
	var answer envelope
	if json.Unmarshal(raw, &answer) == nil && len(answer.Errors) > 0 {
		apiErr.Code, apiErr.Message = answer.Errors[0].Code, answer.Errors[0].Message
		return apiErr
	}
	apiErr.Message = strings.TrimSpace(string(raw))
	return apiErr
}

// find is the one item on any page of a list that matches, or nil.
func find[T any](ctx context.Context, c *Client, path string, query url.Values, matches func(T) bool) (*T, error) {
	query.Set("per_page", strconv.Itoa(pageSize))
	for page := 1; page <= maxPages; page++ {
		query.Set("page", strconv.Itoa(page))
		var items []T
		if err := c.do(ctx, http.MethodGet, path+"?"+query.Encode(), nil, &items); err != nil {
			return nil, err
		}
		for i := range items {
			if matches(items[i]) {
				return &items[i], nil
			}
		}
		if len(items) < pageSize {
			return nil, nil
		}
	}
	return nil, fmt.Errorf("cloudflare: %s has more than %d pages", path, maxPages)
}

// Zone is a domain.
type Zone struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

// FindZone is the zone of a domain in the account, or nil.
func (c *Client) FindZone(ctx context.Context, name string) (*Zone, error) {
	account, err := url.PathUnescape(strings.TrimPrefix(c.account, "/accounts/"))
	if err != nil {
		return nil, err
	}
	return find(ctx, c, "/zones", url.Values{"name": {name}, "account.id": {account}}, func(z Zone) bool { return z.Name == name })
}
