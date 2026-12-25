package kubernetes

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

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/validate/content"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
)

// APIClient reads and creates single resources over plain HTTP. It is for code
// that needs a few known paths, and not the size of a client-go clientset.
type APIClient struct {
	server *url.URL
	http   *http.Client
}

// NewAPIClient reaches config's server through transport, which must
// authenticate its requests: of config, only the address and timeout are used.
func NewAPIClient(config *rest.Config, transport http.RoundTripper) (*APIClient, error) {
	if transport == nil {
		return nil, errors.New("a transport is required to reach the kubernetes api server")
	}
	server, _, err := rest.DefaultServerUrlFor(config)
	if err != nil {
		return nil, fmt.Errorf("kubernetes api server address: %w", err)
	}
	return &APIClient{server: server, http: &http.Client{
		Transport: transport, Timeout: config.Timeout,
		// The transport would send the credentials to wherever it is redirected.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

// Get reads the resource at segments, such as "api", "v1", "namespaces", "default".
func (c *APIClient) Get(ctx context.Context, out any, segments ...string) error {
	return c.do(ctx, http.MethodGet, nil, out, segments)
}

// Create posts body, which must hold its apiVersion and kind, to segments.
func (c *APIClient) Create(ctx context.Context, body, out any, segments ...string) error {
	return c.do(ctx, http.MethodPost, body, out, segments)
}

func (c *APIClient) do(ctx context.Context, method string, body, out any, segments []string) error {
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
