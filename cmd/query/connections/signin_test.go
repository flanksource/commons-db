package connections

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/flanksource/commons-db/connection/plugin"
	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/query"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const signInPlugin = `#!/bin/sh
touch "$0.started"
while read -r line; do
  id=$(printf '%s' "$line" | sed 's/.*"id":\([0-9][0-9]*\).*/\1/')
  case "$line" in
    *'"initialize"'*) result='{"protocol":"flanksource.connections/v1","type":"TYPE","capabilities":[CAPABILITIES]}' ;;
    *'"signin/status"'*) result='{"state":"required","message":"the session has expired","command":"acme login"}' ;;
    *'"signin/start"'*) result='{"id":"s1","url":"https://login.example.com/authorize","expiresAt":"2030-01-02T03:04:05Z"}' ;;
    *'"signin/poll"'*) result='{"state":"signed_in","user":"ada"}' ;;
  esac
  printf '{"jsonrpc":"2.0","id":%s,"result":%s}\n' "$id" "$result"
done
`

var _ = Describe("signing in to a plugin's connection", func() {
	const ref = "connection://acme/uat"
	var dir string
	var handler http.Handler
	var host string
	var signInHosts []string

	request := func(method, path, from, body string, headers ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/v1/connections/signin"+path, strings.NewReader(body))
		r.RemoteAddr = from
		r.Host = host
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		for i := 0; i < len(headers); i += 2 {
			r.Header.Set(headers[i], headers[i+1])
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	started := func(typ string) bool {
		_, err := os.Stat(filepath.Join(dir, "connection-"+typ+".started"))
		return err == nil
	}
	const here = "127.0.0.1:5000"

	BeforeEach(func() {
		host = "localhost:8080"
		signInHosts = nil
	})

	JustBeforeEach(func() {
		dir = GinkgoT().TempDir()
		for typ, capabilities := range map[string]string{"acme": `"signin"`, "zeta": ""} {
			script := strings.NewReplacer("TYPE", typ, "CAPABILITIES", capabilities).Replace(signInPlugin)
			Expect(os.WriteFile(filepath.Join(dir, "connection-"+typ), []byte(script), 0o700)).To(Succeed())
		}
		registry := plugin.Open(plugin.Options{Binaries: plugin.Discover(plugin.SearchPath{Dirs: dir})})
		DeferCleanup(func(ctx SpecContext) { _ = registry.Close(ctx) })
		ctx := dbcontext.NewContext(context.Background())
		service, err := New(Options{Plugins: registry, SignInHosts: signInHosts, Context: func() dbcontext.Context { return ctx }, Virtual: configCatalog{},
			DecodeBody: func(_ context.Context, body map[string]any) (map[string]any, error) { return body, nil },
			Profiles:   func(context.Context) ([]query.Profile, error) { return nil, nil }})
		Expect(err).NotTo(HaveOccurred())
		handler = service.Handler("/api/v1", http.NotFoundHandler())
	})

	It("checks, starts and follows a login", func() {
		status := request(http.MethodGet, "?ref="+url.QueryEscape(ref), here, "")
		Expect(status.Code).To(Equal(http.StatusOK), status.Body.String())
		Expect(status.Body).To(MatchJSON(`{"state":"required","message":"the session has expired","command":"acme login"}`))
		begun := request(http.MethodPost, "", here, `{"ref":"`+ref+`"}`)
		Expect(begun.Body).To(MatchJSON(`{"id":"s1","url":"https://login.example.com/authorize","expiresAt":"2030-01-02T03:04:05Z"}`))
		Expect(request(http.MethodGet, "/s1?ref="+url.QueryEscape(ref), here, "").Body).To(MatchJSON(`{"state":"signed_in","user":"ada"}`))
	})

	It("has nothing to say of a connection without a login, starting only its own plugin", func() {
		Expect(request(http.MethodGet, "?ref="+url.QueryEscape("connection://archive"), here, "").Body).To(MatchJSON(`{"state":"unsupported"}`))
		Expect([]bool{started("acme"), started("zeta")}).To(Equal([]bool{false, false}))
		Expect(request(http.MethodGet, "?ref="+url.QueryEscape("connection://zeta/uat"), here, "").Body).To(MatchJSON(`{"state":"unsupported"}`))
		Expect(started("acme")).To(BeFalse())
		Expect(request(http.MethodPost, "", here, `{"ref":"connection://zeta/uat"}`).Code).To(Equal(http.StatusNotImplemented))
	})

	It("rejects an untrusted host even with a matching origin and local peer", func() {
		host = "untrusted.example:8080"
		response := request(http.MethodPost, "", here, `{"ref":"`+ref+`"}`, "Origin", "http://"+host)
		Expect(response.Code).To(Equal(http.StatusForbidden))
		Expect(started("acme")).To(BeFalse())
	})

	Context("with a configured sign-in host", func() {
		BeforeEach(func() { signInHosts = []string{"query.example"} })

		It("replaces the default hosts and still checks the browser address", func() {
			const body = `{"ref":"` + ref + `"}`
			Expect(request(http.MethodPost, "", here, body).Code).To(Equal(http.StatusForbidden))
			host = "query.example:8080"
			Expect(request(http.MethodPost, "", "192.0.2.7:5000", body).Code).To(Equal(http.StatusConflict))
			Expect(request(http.MethodPost, "", here, body).Code).To(Equal(http.StatusOK))
		})
	})

	It("starts none for a browser on another machine, and says what to run", func() {
		for _, refused := range []*httptest.ResponseRecorder{
			request(http.MethodPost, "", "192.0.2.7:5000", `{"ref":"`+ref+`"}`),
			request(http.MethodPost, "", here, `{"ref":"`+ref+`"}`, "X-Forwarded-For", "192.0.2.7"),
			request(http.MethodPost, "", here, `{"ref":"`+ref+`"}`, "Forwarded", "for=192.0.2.7"),
		} {
			Expect(refused.Code).To(Equal(http.StatusConflict))
			Expect(refused.Body.String()).To(And(ContainSubstring("acme login"), Not(ContainSubstring("https://"))))
		}
	})

	It("starts none for a form another site posts", func() {
		Expect(request(http.MethodPost, "", here, `{"ref":"`+ref+`"}`, "Content-Type", "text/plain").Code).To(Equal(http.StatusUnsupportedMediaType))
	})
})
