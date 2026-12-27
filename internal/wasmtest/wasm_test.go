//go:build js && wasm

// Package wasmtest checks the WebAssembly build from the outside, as a Worker
// uses it. It is a package of its own because Ginkgo does not build for js/wasm.
package wasmtest

import (
	gocontext "context"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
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
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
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
	plain, err := (&http.Client{Transport: http1.TransportContext(ctx)}).Get(server.URL)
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

const kubeconfig = `{"apiVersion":"v1","kind":"Config","current-context":"c",
"contexts":[{"name":"c","context":{"cluster":"c","user":"u"}}],
"clusters":[{"name":"c","cluster":{"server":%q,"certificate-authority-data":%q}}],
"users":[{"name":"u","user":{"token":"kube-token"}}]}`

func TestTLSThroughAnAttachedTransport(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"asked":%q}`, r.Header.Get("Authorization")+" "+r.URL.Path)
	}))
	defer server.Close()
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	ctx := resolving(map[string]models.Connection{
		"cluster": {Name: "cluster", Type: models.ConnectionTypeKubernetes, Certificate: fmt.Sprintf(kubeconfig, server.URL, base64.StdEncoding.EncodeToString(ca))},
	})
	attached := ctx.WithHTTPTransport(&http.Transport{DialContext: func(ctx gocontext.Context, network, address string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}})

	config, err := connection.KubeconfigConnection{ConnectionName: "connection://cluster"}.RESTConfig(attached)
	if err != nil {
		t.Fatal(err)
	}
	api, err := connection.KubernetesAPI(attached, config)
	if err != nil {
		t.Fatal(err)
	}
	var namespace struct{ Asked string }
	if err := api.Get(attached, &namespace, "api", "v1", "namespaces", "uat"); err != nil {
		t.Fatal(err)
	}
	if want := "Bearer kube-token /api/v1/namespaces/uat"; namespace.Asked != want {
		t.Errorf("the api server was asked %q, want %q", namespace.Asked, want)
	}
	if _, err := connection.KubernetesAPI(ctx, config); !errors.Is(err, context.ErrWebAssembly) {
		t.Errorf("a cluster's ca without a transport that dials: %v", err)
	}
	config.ExecProvider = &clientcmdapi.ExecConfig{Command: "login"}
	if _, err := connection.KubernetesAPI(attached, config); !errors.Is(err, context.ErrWebAssembly) {
		t.Errorf("exec credentials: %v", err)
	}

	private := connection.HTTPConnection{TLS: connection.TLSConfig{CA: types.EnvVar{ValueStatic: string(ca)}}}
	response, err := (&http.Client{Transport: private.TransportContext(attached)}).Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Errorf("transport with a private ca: %s", response.Status)
	}
	client, err := connection.CreateHTTPClient(attached, private)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.R(attached).Get(server.URL); err != nil {
		t.Errorf("client with a private ca: %v", err)
	}
	if _, err := connection.CreateHTTPClient(ctx.WithHTTPTransport(&http.Transport{}), private); !errors.Is(err, context.ErrWebAssembly) {
		t.Errorf("a private ca through fetch: %v", err)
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

	if _, err := (connection.KubeconfigConnection{}).RESTConfig(context.New()); !errors.Is(err, context.ErrWebAssembly) {
		t.Errorf("the ambient cluster: %v", err)
	}

	timeout := connection.HTTPConnection{TLS: connection.TLSConfig{HandshakeTimeout: time.Second}}
	if _, err := connection.CreateHTTPClient(context.New(), timeout); !errors.Is(err, context.ErrWebAssembly) {
		t.Errorf("client with a handshake timeout: %v", err)
	}

	insecure := connection.HTTPConnection{TLS: connection.TLSConfig{InsecureSkipVerify: true}}
	if _, err := connection.CreateHTTPClient(context.New(), insecure); !errors.Is(err, context.ErrWebAssembly) {
		t.Errorf("client with tls settings: %v", err)
	}
	if _, err := insecure.TransportContext(context.New()).RoundTrip(httptest.NewRequest(http.MethodGet, "https://example.com", nil)); !errors.Is(err, context.ErrWebAssembly) {
		t.Errorf("transport with tls settings: %v", err)
	}
}
