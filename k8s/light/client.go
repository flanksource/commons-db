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
	"strings"
	"sync/atomic"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/validate/content"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

var nextClientID atomic.Uint64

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
		Transport: transport, Timeout: timeout,
		// The transport would send the credentials to wherever it is redirected.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

// CacheScope distinguishes clients even when two credentials share an API server.
func (c *Client) CacheScope() string { return fmt.Sprintf("light-%d", c.id) }

// Get reads the resource at segments, such as "api", "v1", "namespaces", "default".
func (c *Client) Get(ctx context.Context, out any, segments ...string) error {
	return c.do(ctx, http.MethodGet, nil, out, segments, nil)
}

// Create posts body, which must hold its apiVersion and kind, to segments.
func (c *Client) Create(ctx context.Context, body, out any, segments ...string) error {
	return c.do(ctx, http.MethodPost, body, out, segments, nil)
}

func (c *Client) do(ctx context.Context, method string, body, out any, segments []string, query url.Values) error {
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
	request, err := http.NewRequestWithContext(ctx, method, c.server.JoinPath(segments...).String(), payload)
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

	response, err := c.http.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close() //nolint:errcheck
	content, err := io.ReadAll(response.Body)
	if err != nil {
		return fmt.Errorf("%s %s: read response: %w", method, request.URL.Path, err)
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return responseError(request, response, content)
	}
	if err := json.Unmarshal(content, out); err != nil {
		return fmt.Errorf("%s %s: decode response: %w", method, request.URL.Path, err)
	}
	return nil
}

func responseError(request *http.Request, response *http.Response, content []byte) error {
	var status metav1.Status
	if err := json.Unmarshal(content, &status); err == nil && status.Kind == "Status" {
		return fmt.Errorf("%s %s: %w", request.Method, request.URL.Path, &apierrors.StatusError{ErrStatus: status})
	}
	return fmt.Errorf("%s %s: %s", request.Method, request.URL.Path, response.Status)
}
