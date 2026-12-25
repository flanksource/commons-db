//go:build js && wasm

package wasmtest

import (
	"bytes"
	"compress/gzip"
	gocontext "context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/k8s/light"
	"github.com/flanksource/commons-db/kubernetes"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/types"
)

func TestClusterReferences(t *testing.T) {
	var release bytes.Buffer
	gz := gzip.NewWriter(&release)
	if _, err := gz.Write([]byte(`{"config":{"db":{"host":"primary"}},"chart":{"values":{"db":{"host":"default"}}}}`)); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	encode := base64.StdEncoding.EncodeToString
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/namespaces/team/secrets/app":
			fmt.Fprint(w, `{"data":{"key":"YWJj"}}`)
		case "GET /api/v1/namespaces/team/configmaps/app":
			fmt.Fprint(w, `{"data":{"key":"setting"}}`)
		case "GET /api/v1/namespaces/team/secrets":
			fmt.Fprintf(w, `{"items":[{"metadata":{"name":"app"},"data":{"release":%q}}]}`, encode([]byte(encode(release.Bytes()))))
		case "POST /api/v1/namespaces/team/serviceaccounts/reader/token":
			var body struct{ Kind, APIVersion string }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Kind != "TokenRequest" || body.APIVersion != "authentication.k8s.io/v1" {
				t.Errorf("token request: %+v %v", body, err)
			}
			fmt.Fprintf(w, `{"status":{"token":"issued","expirationTimestamp":%q}}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		case "GET /api/v1/namespaces/team/services/app":
			fmt.Fprint(w, `{"spec":{"clusterIP":"10.0.0.1"}}`)
		case "GET /apis/networking.k8s.io/v1/namespaces/team/ingresses/app":
			fmt.Fprint(w, `{"spec":{"rules":[{"host":"app.example.com"}]}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	api, err := light.New(server.URL, http.DefaultTransport, time.Second*5)
	if err != nil {
		t.Fatal(err)
	}
	base := context.New().WithKubeContextClients(func(o kubernetes.Options) (*light.Client, error) {
		if o.Kubecontext != "test" || o.Kubeconfig != "cluster" {
			return nil, fmt.Errorf("unexpected cluster %q", o.Kubecontext)
		}
		return api, nil
	})
	ctx, err := base.Wrap(gocontext.Background()).WithConnectionKubernetes(&models.Connection{Properties: types.JSONStringMap{"kubeconfig": "cluster", "kubecontext": "test"}})
	if err != nil {
		t.Fatal(err)
	}
	for ref, want := range map[string]string{
		"secret://app/key":        "abc",
		"configmap://app/key":     "setting",
		"helm://app/db.host":      "primary",
		"serviceaccount://reader": "issued",
		"svc://app:8080":          "http://app.team.svc.cluster.local:8080",
		"ip://app:8080":           "http://10.0.0.1:8080",
		"host://app":              "http://app.example.com",
	} {
		got, err := ctx.Wrap(gocontext.Background()).ResolveConnectionURL(ref, models.ConnectionTypeHTTP, "team")
		if err != nil || got != want {
			t.Errorf("%s: got %q, %v, want %q", ref, got, err, want)
		}
	}
}
