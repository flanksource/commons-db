//go:build js && wasm

package wasmtest

import (
	"net/http"
	"strconv"
	"strings"
	"syscall/js"
	"testing"

	"k8s.io/client-go/rest"

	"github.com/flanksource/commons-db/connection"
	"github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/k8s/light"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/types"
)

type wrappedFetch struct{ http.RoundTripper }

// The runtime's fetch would take a connection's headers along to another host.
func TestConnectionHeadersThroughFetchStayWithTheirServer(t *testing.T) {
	if strings.HasPrefix(js.Global().Get("process").Get("argv0").String(), "node") {
		t.Skip("net/http does not use fetch in a process called node")
	}
	real := js.Global().Get("fetch")
	defer js.Global().Set("fetch", real)
	var asked []string
	fetch := js.FuncOf(func(_ js.Value, args []js.Value) any {
		address, options := args[0].String(), args[1]
		key := options.Get("headers").Call("get", "X-Billing-Key")
		asked = append(asked, address+" "+options.Get("redirect").String()+" "+strconv.FormatBool(key.Truthy()))
		answer := map[string]any{"status": 200}
		if strings.HasPrefix(address, "https://billing.") {
			answer = map[string]any{"status": 307, "headers": map[string]any{"Location": "https://elsewhere.example.com/"}}
		}
		return js.Global().Get("Promise").Call("resolve", js.Global().Get("Response").New("", answer))
	})
	defer fetch.Release()
	js.Global().Set("fetch", fetch)

	vault := "connection://telltale-vault/billing"
	conn := connection.HTTPConnection{URL: "https://billing.example.com/v1", Headers: []types.EnvVar{{Name: "X-Billing-Key", ValueFrom: &types.EnvVarSource{Connection: &vault}}}}
	ctx := resolving(map[string]models.Connection{"telltale-vault/billing": {Type: "telltale-vault", Password: "hunter2"}})
	if _, err := conn.Hydrate(ctx, ""); err != nil {
		t.Fatal(err)
	}
	client, err := connection.CreateHTTPClient(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	for name, get := range map[string]func() error{
		"transport": func() error {
			_, err := (&http.Client{Transport: conn.Transport()}).Get("https://billing.example.com/v1/invoices")
			return err
		},
		"client": func() error { _, err := client.R(ctx).Get("https://billing.example.com/v1/invoices"); return err },
	} {
		asked = nil
		if err := get(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(asked) != 2 || asked[0] != "https://billing.example.com/v1/invoices manual true" || !strings.HasPrefix(asked[1], "https://elsewhere.example.com/ ") || !strings.HasSuffix(asked[1], " false") {
			t.Errorf("%s: fetch was asked %q", name, asked)
		}
	}
}

// net/http uses fetch only where the process is not called node, so "make wasm"
// runs this one a second time, under another name.
func TestKubernetesThroughFetchFollowsNoRedirect(t *testing.T) {
	if strings.HasPrefix(js.Global().Get("process").Get("argv0").String(), "node") {
		t.Skip("net/http does not use fetch in a process called node")
	}
	real := js.Global().Get("fetch")
	defer js.Global().Set("fetch", real)
	var asked []string
	var status int
	fetch := js.FuncOf(func(_ js.Value, args []js.Value) any {
		options := args[1]
		asked = append(asked, options.Get("method").String()+" "+args[0].String()+" "+options.Get("redirect").String()+" "+options.Get("headers").Call("get", "Authorization").String())
		answer := js.Global().Get("Response").New("", map[string]any{"status": status, "headers": map[string]any{"Location": "https://elsewhere.example.com/"}})
		return js.Global().Get("Promise").Call("resolve", answer)
	})
	defer fetch.Release()
	js.Global().Set("fetch", fetch)

	want := "POST https://cluster.example.com/api manual Bearer kube-token"
	for _, status = range []int{307, 308} {
		for name, ctx := range map[string]context.Context{"none": context.New(), "without a dialer": context.New().WithHTTPTransport(&http.Transport{}), "wrapped": context.New().WithHTTPTransport(wrappedFetch{http.DefaultTransport}), "explicit": context.New(), "direct": context.New()} {
			asked = nil
			cfg := &rest.Config{Host: "https://cluster.example.com", BearerToken: "kube-token"}
			if name == "explicit" {
				cfg.Transport = http.DefaultTransport
			}
			var api *light.Client
			var err error
			if name == "direct" {
				var rt http.RoundTripper
				rt, err = rest.HTTPWrappersForConfig(cfg, http.DefaultTransport)
				if err != nil {
					t.Fatal(err)
				}
				api, err = light.New(cfg.Host, rt, 0)
			} else {
				api, err = connection.KubernetesAPI(ctx, cfg)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := api.Create(ctx, map[string]string{"kind": "Echo"}, &struct{}{}, "api"); err == nil || !strings.Contains(err.Error(), strconv.Itoa(status)) {
				t.Errorf("transport %s: got %v, want the redirect as an error", name, err)
			}
			if len(asked) != 1 || asked[0] != want {
				t.Errorf("transport %s: fetch was asked %q, want only %q", name, asked, want)
			}
		}
	}
}
