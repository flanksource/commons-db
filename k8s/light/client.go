// Package light implements the Kubernetes HTTP operations used during connection resolution.
package light

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/validate/content"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

var nextClientID atomic.Uint64

const maxResponseBytes = 8 << 20

// Client reads and creates Kubernetes resources over HTTP.
type Client struct {
	id     uint64
	server *url.URL
	http   *http.Client
}

// New requires an authenticated transport. The server may include a cluster path prefix.
func New(address string, transport http.RoundTripper, timeout time.Duration) (*Client, error) {
	server, err := url.Parse(address)
	if err != nil || server.Hostname() == "" || (server.Scheme != "http" && server.Scheme != "https") || server.User != nil || server.RawQuery != "" || server.Fragment != "" {
		return nil, errors.New("invalid kubernetes api server URL")
	}
	if transport == nil {
		return nil, errors.New("a transport is required to reach the kubernetes api server")
	}
	return &Client{id: nextClientID.Add(1), server: server, http: &http.Client{
		Transport: withoutFetchRedirects(transport), Timeout: timeout,
		// The transport would send the credentials to wherever it is redirected.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

// CacheScope distinguishes clients even when two credentials share an API server.
func (c *Client) CacheScope() string { return fmt.Sprintf("light-%d", c.id) }

// Get reads the resource at segments, such as "api", "v1", "namespaces", "default".
func (c *Client) Get(ctx context.Context, out any, segments ...string) error {
	return c.do(ctx, readResource, nil, out, segments, nil)
}

// Create posts body, which must hold its apiVersion and kind, to segments.
func (c *Client) Create(ctx context.Context, body, out any, segments ...string) error {
	return c.do(ctx, createResource, body, out, segments, nil)
}

type operation struct {
	method string
	retry  bool
}

var (
	readResource   = operation{method: http.MethodGet, retry: true}
	createResource = operation{method: http.MethodPost}
	createToken    = operation{method: http.MethodPost, retry: true}
)

func (c *Client) do(ctx context.Context, op operation, body, out any, segments []string, query url.Values) error {
	if c.http.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.http.Timeout)
		defer cancel()
	}
	for _, segment := range segments {
		if problems := content.IsPathSegmentName(segment); segment == "" || len(problems) > 0 {
			return fmt.Errorf("invalid kubernetes api path segment %q in %q: %s", segment, segments, strings.Join(append(problems, "must be a name"), ", "))
		}
	}
	var payload io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode %T: %w", body, err)
		}
		payload = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, op.method, c.server.JoinPath(segments...).String(), payload)
	if err != nil {
		return err
	}
	request.URL.RawQuery = query.Encode()
	request.Header.Set("Accept", "application/json")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	// The transport may be a copy made for this client, whose idle connections
	// nothing else would close.
	request.Close = true

	response, err := c.send(request, op.retry)
	if err != nil {
		return err
	}
	defer response.Body.Close() //nolint:errcheck
	content, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if err != nil {
		return fmt.Errorf("%s %s: read response: %w", op.method, request.URL.Path, err)
	}
	if len(content) > maxResponseBytes {
		return fmt.Errorf("%s %s: response exceeds %d bytes", op.method, request.URL.Path, maxResponseBytes)
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return responseError(request, response, content)
	}
	if err := json.Unmarshal(content, out); err != nil {
		return fmt.Errorf("%s %s: decode response: %w", op.method, request.URL.Path, err)
	}
	return nil
}

// Match client-go's server-directed retries for reads and TokenRequests.
func (c *Client) send(req *http.Request, retry bool) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		resp, err := c.http.Do(req)
		if err != nil {
			return nil, err
		}
		if !retry || attempt >= 10 || (resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode < 500) {
			return resp, nil
		}
		seconds, err := strconv.ParseUint(resp.Header.Get("Retry-After"), 10, 31)
		if err != nil {
			return resp, nil
		}
		if err := resp.Body.Close(); err != nil {
			return nil, err
		}
		select {
		case <-req.Context().Done():
			return nil, req.Context().Err()
		case <-time.After(time.Duration(seconds) * time.Second):
		}
		req = req.Clone(req.Context())
		if req.GetBody != nil {
			req.Body, err = req.GetBody()
			if err != nil {
				return nil, err
			}
		}
	}
}

func responseError(request *http.Request, response *http.Response, content []byte) error {
	var status metav1.Status
	if err := json.Unmarshal(content, &status); err == nil && status.Kind == "Status" {
		return fmt.Errorf("%s %s: %w", request.Method, request.URL.Path, &apierrors.StatusError{ErrStatus: status})
	}
	return fmt.Errorf("%s %s: %s", request.Method, request.URL.Path, response.Status)
}
