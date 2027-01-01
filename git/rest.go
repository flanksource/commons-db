package git

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/observability"
	commonshttp "github.com/flanksource/commons/http"
	"github.com/flanksource/commons/http/middlewares"
)

const (
	restTimeout      = 30 * time.Second
	errorBodyExcerpt = 512
)

// APIError is a non-2xx provider API response.
type APIError struct {
	Provider   string
	Method     string
	URL        string
	StatusCode int
	Body       string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("%s API %s %s returned HTTP %d: %s", e.Provider, e.Method, e.URL, e.StatusCode, e.Body)
}

// restClient is an HTTPS-only JSON client for one provider API base URL.
type restClient struct {
	provider     string
	base         *url.URL
	http         *commonshttp.Client
	installation *githubInstallation
	tls          commonshttp.TLSConfig
	defensive    bool
}

// restClientOptions configures newRESTClient for one Provider API at BaseURL,
// authenticating with the Authorization header, or with a bearer token from
// Client.TokenSource when it is set; Client shares transports.
type restClientOptions struct {
	Provider      string
	BaseURL       string
	TLS           TLS
	Authorization string
	Client        ClientOptions
	Installation  *githubInstallation
}

// newRESTClient refuses a non-HTTPS base URL, verifies TLS (unless the
// connection opts out), refuses redirects to non-HTTPS URLs, times out after
// 30s and attaches the "git" observability feature.
func newRESTClient(options restClientOptions) (*restClient, error) {
	provider, tls, authorization := options.Provider, options.TLS, options.Authorization
	base, err := parseAPIBase(provider, options.BaseURL)
	if err != nil {
		return nil, err
	}
	tlsOptions := commonshttp.TLSConfig{CA: tls.CA, Cert: tls.Cert, Key: tls.Key, InsecureSkipVerify: tls.InsecureSkipVerify}
	var client *commonshttp.Client
	if options.Client.TransportPool != nil {
		client, err = options.Client.TransportPool.Client(commonshttp.TransportOptions{Endpoint: base.String(), TLS: tlsOptions,
			SecurityNamespace: options.Client.SecurityNamespace + "\x00" + authorization})
	} else {
		client, err = commonshttp.NewClient().TLSConfig(tlsOptions)
	}
	if err != nil {
		return nil, fmt.Errorf("%s API TLS: %w", provider, err)
	}
	var credentialHost string
	if options.Client.TokenSource != nil || options.Installation != nil {
		credentialHost = base.Host
	}
	client.Timeout(restTimeout).Use(requireAPIOrigin(provider, credentialHost)).Header("Accept", "application/json")
	if source := options.Client.TokenSource; source != nil {
		client.Use(bearerFrom(provider, source))
	} else if options.Installation == nil {
		client.Header("Authorization", authorization)
	}
	client.Use(func(next http.RoundTripper) http.RoundTripper {
		return middlewares.RoundTripperFunc(func(request *http.Request) (*http.Response, error) {
			return observability.ApplyHTTPObservability(dbcontext.NewContext(request.Context()), "git", next, nil).RoundTrip(request)
		})
	})
	if options.Client.Defensive {
		// Defensive must wrap the concrete transport, and the middleware Use registers last
		// sits innermost.
		client.Use(commonshttp.Defensive(commonshttp.DefensiveOptions{Public: true, Redirect: true}))
	}
	return &restClient{provider: provider, base: base, http: client, installation: options.Installation,
		tls: tlsOptions, defensive: options.Client.Defensive}, nil
}

// bearerFrom authenticates each request with a bearer token source hands out for it.
func bearerFrom(provider string, source func(context.Context) (string, error)) middlewares.Middleware {
	return func(next http.RoundTripper) http.RoundTripper {
		return middlewares.RoundTripperFunc(func(req *http.Request) (*http.Response, error) {
			token, err := source(req.Context())
			if err != nil {
				return nil, fmt.Errorf("%s API access token: %w", provider, err)
			}
			req = req.Clone(req.Context())
			req.Header.Set("Authorization", "Bearer "+token)
			return next.RoundTrip(req)
		})
	}
}

// requireAPIOrigin requires HTTPS on every hop and keeps dynamic credentials on their host.
func requireAPIOrigin(provider, credentialHost string) middlewares.Middleware {
	return func(next http.RoundTripper) http.RoundTripper {
		return middlewares.RoundTripperFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Scheme != "https" {
				return nil, fmt.Errorf("%s API redirected to a non-HTTPS URL", provider)
			}
			if credentialHost != "" && !strings.EqualFold(req.URL.Host, credentialHost) {
				return nil, fmt.Errorf("%s API redirected outside %s", provider, credentialHost)
			}
			return next.RoundTrip(req)
		})
	}
}

// endpoint is base + an already-escaped path + query.
func (c *restClient) endpoint(path string, query url.Values) string {
	endpoint := c.base.String() + path
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	return endpoint
}

// restRequest is one provider API call: Body is sent as JSON (when non-nil)
// to Endpoint, an absolute URL on the base host, and a 2xx response is
// decoded into Out (when non-nil).
type restRequest struct {
	Method   string
	Endpoint string
	Body     any
	// Out decodes the JSON response, or receives the raw body when it is an io.Writer.
	Out any
	// Accept replaces the default application/json.
	Accept string
}

// do sends options and returns the response headers.
func (c *restClient) do(ctx context.Context, options restRequest) (headers http.Header, err error) {
	method, endpoint, body, out := options.Method, options.Endpoint, options.Body, options.Out
	target, err := url.Parse(endpoint)
	if err != nil || !strings.EqualFold(target.Host, c.base.Host) {
		return nil, fmt.Errorf("%s API URL %q is not on %s", c.provider, endpoint, c.base.Host)
	}
	request := c.http.R(ctx)
	if c.installation != nil {
		if target.Scheme != "https" {
			return nil, fmt.Errorf("%s API requires HTTPS", c.provider)
		}
		token, err := c.installation.apiToken(ctx, target)
		if err != nil {
			return nil, err
		}
		request.Header("Authorization", "Bearer "+token)
	}
	if options.Accept != "" {
		request.Header("Accept", options.Accept)
	}
	if body != nil {
		request.Header("Content-Type", "application/json")
		if err := request.Body(body); err != nil {
			return nil, fmt.Errorf("%s API %s %s: encode body: %w", c.provider, method, endpoint, err)
		}
	}
	response, err := request.Do(method, endpoint)
	if err != nil {
		return nil, fmt.Errorf("%s API %s %s failed: %w", c.provider, method, endpoint, err)
	}
	defer func() {
		var drainErr error
		if response.StatusCode >= 200 && response.StatusCode < 300 {
			_, drainErr = io.Copy(io.Discard, response.Body)
		}
		closeErr := response.Body.Close()
		if drainErr != nil || closeErr != nil {
			err = errors.Join(err, drainErr, closeErr)
		}
	}()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		excerpt, _ := io.ReadAll(io.LimitReader(response.Body, errorBodyExcerpt))
		return nil, &APIError{Provider: c.provider, Method: method, URL: endpoint, StatusCode: response.StatusCode,
			Body: strings.TrimSpace(string(excerpt))}
	}
	if writer, ok := out.(io.Writer); ok {
		if _, err := io.Copy(writer, response.Body); err != nil {
			return nil, fmt.Errorf("%s API %s %s: read response: %w", c.provider, method, endpoint, err)
		}
	} else if out != nil {
		if err := json.NewDecoder(response.Body).Decode(out); err != nil {
			return nil, fmt.Errorf("%s API %s %s: decode response: %w", c.provider, method, endpoint, err)
		}
	}
	return response.Header, nil
}

func isStatus(err error, status int) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == status
}
