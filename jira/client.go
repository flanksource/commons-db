// Package jira is a thin Jira REST API v3 transport: authentication, site and
// OAuth cloud resolution, error redaction and the raw read/write calls. It
// returns Jira's JSON as json.RawMessage; modelling it (ADF, issues, sync) is
// the caller's concern.
package jira

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	httpclient "github.com/flanksource/commons/http"

	"github.com/flanksource/commons-db/connection"
	"github.com/flanksource/commons-db/observability"
)

const (
	atlassianAPI         = "https://api.atlassian.com"
	accessibleResources  = atlassianAPI + "/oauth/token/accessible-resources"
	requestTimeout       = 45 * time.Second
	errorBodyLimit       = 4096
	redactedPlaceholder  = "[REDACTED]"
	observabilityFeature = "jira"
)

// Client calls one Jira site.
type Client struct {
	site     string
	baseURL  string
	cloudID  string
	http     *httpclient.Client
	username string
	password string
	bearer   string
	account  string
}

// Option customises NewClient.
type Option func(*options)

type options struct{ http *httpclient.Client }

// WithHTTPClient makes the caller's client carry the requests. It is the caller
// that configures its logging, HAR capture and transport; NewClient still sets
// its timeout and refuses redirects.
func WithHTTPClient(client *httpclient.Client) Option {
	return func(o *options) { o.http = client }
}

// NewClient validates conn, which must already be hydrated, and resolves the
// site: a bearer connection asks Atlassian which sites the token reaches.
func NewClient(ctx context.Context, conn connection.JiraConnection, opts ...Option) (*Client, error) {
	if err := conn.ValidateResolved(); err != nil {
		return nil, err
	}
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	client := o.http
	if client == nil {
		client = httpclient.NewClient().InsecureSkipVerify(false)
		observability.ApplyHTTPClientObservability(ctx, observabilityFeature, client, nil)
	}
	client.Timeout(requestTimeout).RedirectPolicy(0)
	c := &Client{
		http: client, cloudID: conn.CloudID,
		username: conn.Username.ValueStatic, password: conn.Password.ValueStatic, bearer: conn.Bearer.ValueStatic,
	}
	if c.bearer != "" {
		if err := c.resolveOAuthSite(ctx, conn); err != nil {
			return nil, err
		}
		return c, nil
	}
	site, err := conn.Site()
	if err != nil {
		return nil, err
	}
	c.site, c.baseURL = site, site
	if c.cloudID != "" {
		c.baseURL = cloudBaseURL(c.cloudID)
	}
	return c, nil
}

func cloudBaseURL(cloudID string) string {
	return atlassianAPI + "/ex/jira/" + url.PathEscape(cloudID)
}

// Site is the site URL browse links hang off, such as https://acme.atlassian.net.
func (c *Client) Site() string { return c.site }

// BaseURL is the URL the REST paths are appended to; it differs from Site when
// requests go through the Atlassian API gateway.
func (c *Client) BaseURL() string { return c.baseURL }

// CloudID is the Atlassian cloud id requests are routed by, empty when they go
// straight to the site.
func (c *Client) CloudID() string { return c.cloudID }

// resolveOAuthSite picks the one accessible site that matches the connection's
// URL and cloud id, so a token that reaches several sites must be narrowed.
func (c *Client) resolveOAuthSite(ctx context.Context, conn connection.JiraConnection) error {
	var resources []struct {
		ID     string   `json:"id"`
		URL    string   `json:"url"`
		Scopes []string `json:"scopes"`
	}
	if err := c.JSON(ctx, RequestOptions{URL: accessibleResources}, &resources); err != nil {
		return fmt.Errorf("discover Jira OAuth sites: %w", err)
	}
	var target string
	if conn.URL != "" {
		var err error
		if target, err = conn.Site(); err != nil {
			return err
		}
	}
	matches := make(map[string]string)
	for _, resource := range resources {
		site := strings.TrimRight(resource.URL, "/")
		if resource.ID == "" || site == "" || (target != "" && !strings.EqualFold(site, target)) ||
			(c.cloudID != "" && resource.ID != c.cloudID) || !slices.ContainsFunc(resource.Scopes, jiraScope) {
			continue
		}
		if _, seen := matches[resource.ID]; !seen {
			matches[resource.ID] = site
		}
	}
	switch len(matches) {
	case 0:
		return fmt.Errorf("selected Jira site is not available to the OAuth credentials")
	case 1:
		for id, site := range matches {
			c.cloudID, c.site = id, site
		}
		c.baseURL = cloudBaseURL(c.cloudID)
		return nil
	default:
		return fmt.Errorf("multiple Jira OAuth sites are available; select one with the connection url or cloudID")
	}
}

func jiraScope(scope string) bool {
	_, name, _ := strings.Cut(scope, ":")
	if strings.Contains(name, ":") {
		return strings.HasSuffix(name, ":jira")
	}
	switch name {
	case "jira-work", "jira-user", "jira-project", "jira-configuration", "jira-webhook":
		return true
	default:
		return false
	}
}

// RequestOptions describes one REST call. Path is relative to /rest/api/3 and
// ignored when URL is an absolute URL.
type RequestOptions struct {
	Method  string
	Path    string
	URL     string
	Query   url.Values
	Body    any
	Headers map[string]string
}

func (o RequestOptions) label() string {
	method := o.Method
	if method == "" {
		method = http.MethodGet
	}
	if o.URL != "" {
		return method + " " + o.URL
	}
	return method + " " + o.Path
}

// Request makes an authenticated call and returns the response of a 2xx status;
// the caller closes its body. Any other status is an error carrying the
// truncated, redacted response body.
func (c *Client) Request(ctx context.Context, opts RequestOptions) (*http.Response, error) {
	if opts.Method == "" {
		opts.Method = http.MethodGet
	}
	label := opts.label()
	endpoint := opts.URL
	if endpoint == "" {
		endpoint = c.baseURL + "/rest/api/3" + opts.Path
	}
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Hostname() == "" || parsed.User != nil {
		return nil, fmt.Errorf("invalid Jira request URL")
	}
	host := parsed.Hostname()
	if parsed.Scheme != "https" &&
		(parsed.Scheme != "http" || (!strings.EqualFold(strings.TrimSuffix(host, "."), "localhost") && !net.ParseIP(host).IsLoopback())) {
		return nil, fmt.Errorf("jira request URL requires HTTPS")
	}
	response, err := c.send(ctx, endpoint, opts)
	if err != nil {
		return nil, fmt.Errorf("jira %s: %w", label, err)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		defer response.Body.Close()
		body, err := c.readErrorBody(response.Body)
		if err != nil {
			return nil, fmt.Errorf("jira %s: HTTP %d; read error response: %w", label, response.StatusCode, err)
		}
		return nil, fmt.Errorf("jira %s: HTTP %d: %s", label, response.StatusCode, body)
	}
	return response, nil
}

type streamingBody struct{ io.ReadCloser }

func (c *Client) send(ctx context.Context, endpoint string, opts RequestOptions) (*http.Response, error) {
	headers := make(http.Header)
	headers.Set("Accept", "application/json")
	headers.Set("Authorization", c.authorization())
	for key, value := range opts.Headers {
		headers.Set(key, value)
	}
	if opts.Body != nil && headers.Get("Content-Type") == "" {
		headers.Set("Content-Type", "application/json")
	}
	if body, ok := opts.Body.(streamingBody); ok {
		request, err := http.NewRequestWithContext(ctx, opts.Method, endpoint, body)
		if err != nil {
			return nil, err
		}
		request.Header = headers
		// RoundTrip uses the configured commons transport without pre-reading
		// the body for retries. A partial attachment upload cannot be replayed.
		return c.http.RoundTrip(request)
	}
	request := c.http.R(ctx)
	for key, values := range headers {
		request.Header(key, values[0])
	}
	for key, values := range opts.Query {
		for _, value := range values {
			request.QueryParamAdd(key, value)
		}
	}
	if opts.Body != nil {
		if err := request.Body(opts.Body); err != nil {
			return nil, fmt.Errorf("prepare request body: %w", err)
		}
	}
	response, err := request.Do(opts.Method, endpoint)
	if err != nil {
		return nil, err
	}
	return response.Response, nil
}

// JSON makes a call and decodes its JSON response into out; a nil out discards
// the body.
func (c *Client) JSON(ctx context.Context, opts RequestOptions, out any) error {
	response, err := c.Request(ctx, opts)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(response.Body).Decode(out); err != nil {
		return fmt.Errorf("decode Jira %s: %w", opts.label(), err)
	}
	return nil
}

func (c *Client) authorization() string {
	if c.bearer != "" {
		return "Bearer " + c.bearer
	}
	return "Basic " + basicToken(c.username, c.password)
}

func (c *Client) readErrorBody(reader io.Reader) (string, error) {
	secrets := []string{c.bearer}
	if c.bearer == "" {
		secrets = []string{basicToken(c.username, c.password), c.password}
	}
	// Look far enough past the cut to match any credential that starts in the
	// preview. Never emit text that starts in the lookahead.
	lookahead := 0
	for _, secret := range secrets {
		lookahead = max(lookahead, len(secret)-1)
	}
	data, err := io.ReadAll(io.LimitReader(reader, int64(errorBodyLimit)+int64(lookahead)))
	if err != nil {
		return "", err
	}
	message := string(data)
	var preview strings.Builder
	for pos := 0; pos < min(len(message), errorBodyLimit) && preview.Len() < errorBodyLimit; {
		pos = appendRedacted(&preview, message, pos, secrets)
	}
	return strings.TrimSpace(preview.String()), nil
}

func appendRedacted(preview *strings.Builder, message string, pos int, secrets []string) int {
	for _, secret := range secrets {
		if secret != "" && strings.HasPrefix(message[pos:], secret) {
			if preview.Len()+len(redactedPlaceholder) <= errorBodyLimit {
				preview.WriteString(redactedPlaceholder)
			}
			return pos + len(secret)
		}
	}
	preview.WriteByte(message[pos])
	return pos + 1
}

func basicToken(user, token string) string {
	return base64.StdEncoding.EncodeToString([]byte(user + ":" + token))
}
