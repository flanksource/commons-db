//go:build js && wasm

// Package wasmtest checks the WebAssembly build from the outside, as a Worker
// uses it. It is a package of its own because Ginkgo does not build for js/wasm.
package wasmtest

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/flanksource/commons-db/connection"
	"github.com/flanksource/commons-db/connection/inject"
	"github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/types"
)

const reference = "op://gateway/browser-use/api-key"

func resolving(connections map[string]models.Connection) context.Context {
	return context.New().WithConnectionResolver(func(_ context.Context, name string) (*models.Connection, error) {
		found, ok := connections[strings.TrimPrefix(name, "connection://")]
		if !ok {
			return nil, nil
		}
		return &found, nil
	})
}

func TestConnectionThroughTheCallersReader(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer from-the-reader" {
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer server.Close()
	asked := 0
	ctx := resolving(map[string]models.Connection{
		"browser-use": {Name: "browser-use", Type: models.ConnectionTypeHTTP, URL: "https://api.browser-use.com/v3/mcp", Properties: types.JSONStringMap{"bearer": reference}},
		"local":       {Name: "local", Type: models.ConnectionTypeHTTP, URL: server.URL, Properties: types.JSONStringMap{"bearer": reference}},
	}).WithOnePasswordReader(func(_ context.Context, got string) (string, error) {
		if asked++; got != reference {
			t.Errorf("reader was asked for %q", got)
		}
		return "from-the-reader", nil
	})

	hydrated, err := ctx.HydrateConnectionByURL("connection://browser-use")
	if err != nil {
		t.Fatal(err)
	}
	headers, err := inject.Headers(hydrated)
	if err != nil {
		t.Fatal(err)
	}
	want := inject.Header{Origin: "https://api.browser-use.com", Name: "Authorization", Prefix: "Bearer ", Value: "from-the-reader"}
	if len(headers) != 1 || headers[0] != want {
		t.Fatalf("headers = %+v, want %+v", headers, want)
	}

	http1 := connection.HTTPConnection{ConnectionName: "connection://local"}
	if _, err := http1.Hydrate(ctx, ""); err != nil {
		t.Fatal(err)
	}
	client, err := connection.CreateHTTPClient(ctx, http1)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.R(ctx).Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Errorf("client: %s", response.Status)
	}
	plain, err := (&http.Client{Transport: http1.Transport()}).Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if plain.StatusCode != http.StatusOK {
		t.Errorf("transport: %s", plain.Status)
	}
	if asked != 1 {
		t.Errorf("the reader was asked %d times, want 1: its answer is cached", asked)
	}
}

func TestRefusesWhatNeedsANativeBuild(t *testing.T) {
	properties := func(name, value string) types.JSONStringMap { return types.JSONStringMap{name: value} }
	for name, stored := range map[string]models.Connection{
		"a cluster's secret":         {Password: "secret://name/key"},
		"a config map":               {Username: "configmap://name/key"},
		"a workload url":             {URL: "svc://name.namespace:80"},
		"a kubeconfig context":       {Properties: properties("kubecontext", "production")},
		"a template in the url":      {URL: "https://$(username)@example.com"},
		"a template in a property":   {Properties: properties("bearer", "{{.password}}")},
		"1password without a reader": {Password: reference},
	} {
		stored.Name, stored.Type = "x", models.ConnectionTypeHTTP
		hydrated, err := resolving(map[string]models.Connection{"x": stored}).HydrateConnectionByURL("connection://x")
		if !errors.Is(err, context.ErrWebAssembly) || hydrated != nil {
			t.Errorf("%s: got %v, %v", name, hydrated, err)
		}
	}

	for name, properties := range map[string]types.JSONStringMap{
		"a private ca":         {"bearer": "token", "ca": "pem"},
		"a client certificate": {"bearer": "token", "cert": "pem", "key": "pem"},
	} {
		headers, err := inject.Headers(&models.Connection{Type: models.ConnectionTypeHTTP, URL: "https://example.com", Properties: properties})
		if !errors.Is(err, context.ErrWebAssembly) || headers != nil {
			t.Errorf("headers of a connection with %s: %v, %v", name, headers, err)
		}
	}

	timeout := connection.HTTPConnection{TLS: connection.TLSConfig{HandshakeTimeout: time.Second}}
	if _, err := connection.CreateHTTPClient(context.New(), timeout); !errors.Is(err, context.ErrWebAssembly) {
		t.Errorf("client with a handshake timeout: %v", err)
	}

	insecure := connection.HTTPConnection{TLS: connection.TLSConfig{InsecureSkipVerify: true}}
	if _, err := connection.CreateHTTPClient(context.New(), insecure); !errors.Is(err, context.ErrWebAssembly) {
		t.Errorf("client with tls settings: %v", err)
	}
	if _, err := insecure.Transport().RoundTrip(httptest.NewRequest(http.MethodGet, "https://example.com", nil)); !errors.Is(err, context.ErrWebAssembly) {
		t.Errorf("transport with tls settings: %v", err)
	}
}
