package cloudflare_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"golang.org/x/oauth2"

	"github.com/flanksource/commons-db/cloud/cloudflare"
)

func TestCloudflare(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "cloud/cloudflare")
}

type request struct {
	Line  string
	Query map[string][]string
	Body  any
}

type refusal struct{ status, code int }

var _ = Describe("Client", func() {
	var (
		client  *cloudflare.Client
		asked   []request
		answers map[string]string
		// statuses are those of the first answers. After them it is 200.
		statuses []int
		// refusals are always the answer to a request.
		refusals map[string]refusal
	)

	BeforeEach(func() {
		asked, answers, statuses, refusals = nil, map[string]string{}, nil, map[string]refusal{}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer GinkgoRecover()
			Expect(r.Header.Get("Authorization")).To(Equal("Bearer the-token"))
			got := request{Line: r.Method + " " + strings.TrimPrefix(r.URL.Path, "/client/v4"), Query: r.URL.Query()}
			raw, err := io.ReadAll(r.Body)
			Expect(err).NotTo(HaveOccurred())
			if len(raw) > 0 {
				Expect(json.Unmarshal(raw, &got.Body)).To(Succeed())
			}
			asked = append(asked, got)
			if len(statuses) > 0 {
				status := statuses[0]
				statuses = statuses[1:]
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"success":false,"errors":[{"code":10007,"message":"no"}],"result":null}`))
				return
			}
			if refused, ok := refusals[got.Line]; ok {
				w.WriteHeader(refused.status)
				_, _ = fmt.Fprintf(w, `{"success":false,"errors":[{"code":%d,"message":"no"}],"result":null}`, refused.code)
				return
			}
			answer, ok := answers[got.Line+"#"+r.URL.Query().Get("page")]
			if !ok {
				if answer, ok = answers[got.Line]; !ok {
					answer = `null`
				}
			}
			_, _ = w.Write([]byte(`{"success":true,"errors":[],"result":` + answer + `}`))
		}))
		DeferCleanup(server.Close)
		var err error
		client, err = cloudflare.New(cloudflare.Options{AccountID: "a", Token: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "the-token"}), Endpoint: server.URL + "/client/v4/"})
		Expect(err).NotTo(HaveOccurred())
	})

	It("creates a Worker, uploads a version of it and deploys that", func(ctx SpecContext) {
		answers["POST /accounts/a/workers/workers"] = `{"id":"w","name":"broker"}`
		answers["POST /accounts/a/workers/workers/broker/versions"] = `{"id":"v"}`

		Expect(client.CreateWorker(ctx, "broker")).To(Equal(&cloudflare.Worker{ID: "w", Name: "broker"}))
		version, err := client.UploadVersion(ctx, "broker", cloudflare.Version{MainModule: "worker.mjs", CompatibilityDate: "2026-07-01",
			Modules: []cloudflare.Module{
				{Name: "worker.mjs", ContentType: cloudflare.JavaScriptModule, Content: []byte("export default {}")},
				{Name: "app.wasm", ContentType: cloudflare.WASM, Content: []byte{0, 'a', 's', 'm'}},
			},
			Bindings: []cloudflare.Binding{cloudflare.D1Binding("DB", "d"), cloudflare.SecretBinding("KEY", "s", "SIGNING_KEY"), cloudflare.TextBinding("ADDRESS", ""), cloudflare.ServiceBinding("CEL", "transform")}})
		Expect(err).NotTo(HaveOccurred())
		Expect(client.DeployVersion(ctx, "broker", version)).To(Succeed())
		Expect(client.SetSchedules(ctx, "broker", "*/5 * * * *")).To(Succeed())
		Expect(client.SetSchedules(ctx, "broker")).To(Succeed())
		Expect(client.PutDomain(ctx, "broker", "access.example.com", cloudflare.Zone{ID: "z", Name: "example.com"})).To(Succeed())

		Expect(asked[0].Body).To(HaveKeyWithValue("subdomain", map[string]any{"enabled": false, "previews_enabled": false}))
		Expect(asked[1].Body).To(Equal(map[string]any{"main_module": "worker.mjs", "compatibility_date": "2026-07-01",
			"modules": []any{
				map[string]any{"name": "worker.mjs", "content_type": "application/javascript+module", "content_base64": "ZXhwb3J0IGRlZmF1bHQge30="},
				map[string]any{"name": "app.wasm", "content_type": "application/wasm", "content_base64": "AGFzbQ=="},
			},
			"bindings": []any{
				map[string]any{"type": "d1", "name": "DB", "database_id": "d"},
				map[string]any{"type": "secrets_store_secret", "name": "KEY", "store_id": "s", "secret_name": "SIGNING_KEY"},
				map[string]any{"type": "plain_text", "name": "ADDRESS", "text": ""},
				map[string]any{"type": "service", "name": "CEL", "service": "transform"},
			}}))
		Expect(asked[2].Line).To(Equal("POST /accounts/a/workers/scripts/broker/deployments"))
		Expect(asked[2].Body).To(Equal(map[string]any{"strategy": "percentage", "versions": []any{map[string]any{"version_id": "v", "percentage": 100.0}}}))
		Expect(asked[3].Line).To(Equal("PUT /accounts/a/workers/scripts/broker/schedules"))
		Expect(asked[3].Body).To(Equal([]any{map[string]any{"cron": "*/5 * * * *"}}))
		Expect(asked[4].Body).To(Equal([]any{}))
		Expect(asked[5].Line).To(Equal("PUT /accounts/a/workers/domains"))
		Expect(asked[5].Body).To(Equal(map[string]any{"hostname": "access.example.com", "service": "broker", "zone_id": "z", "zone_name": "example.com", "enabled": true, "previews_enabled": false}))
	})

	DescribeTable("uploads no version that cannot run", func(ctx SpecContext, version cloudflare.Version) {
		_, err := client.UploadVersion(ctx, "broker", version)
		Expect(err).To(HaveOccurred())
		Expect(asked).To(BeEmpty())
	},
		Entry("without its main module", cloudflare.Version{MainModule: "x", CompatibilityDate: "2026-07-01", Modules: []cloudflare.Module{{Name: "y"}}}),
		Entry("without a date", cloudflare.Version{MainModule: "x", Modules: []cloudflare.Module{{Name: "x"}}}),
	)

	It("creates a database and runs its schema", func(ctx SpecContext) {
		answers["POST /accounts/a/d1/database"] = `{"uuid":"d","name":"access"}`
		Expect(client.CreateDatabase(ctx, "access", "eu")).To(Equal(&cloudflare.Database{ID: "d", Name: "access"}))
		Expect(client.Exec(ctx, "d", "CREATE TABLE t (x)")).To(Succeed())
		Expect(client.Exec(ctx, "d", "INSERT INTO t VALUES (?)", "1")).To(Succeed())
		Expect(asked).To(HaveExactElements(
			HaveField("Body", map[string]any{"name": "access", "jurisdiction": "eu"}),
			Equal(request{Line: "POST /accounts/a/d1/database/d/query", Query: map[string][]string{}, Body: map[string]any{"sql": "CREATE TABLE t (x)"}}),
			HaveField("Body", map[string]any{"sql": "INSERT INTO t VALUES (?)", "params": []any{"1"}}),
		))
	})

	It("says which statement failed, though the answer is a success", func(ctx SpecContext) {
		answers["POST /accounts/a/d1/database/d/query"] = `[{"success":true,"results":[]},{"success":false}]`
		Expect(client.Exec(ctx, "d", "A; B")).To(MatchError(ContainSubstring("statement 2")))
	})

	It("does not change a secret again when it cannot tell, nor somewhere else", func(ctx SpecContext) {
		elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { Fail("sent the secret on") }))
		DeferCleanup(elsewhere.Close)
		changes, status := 0, http.StatusBadGateway
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				_, _ = io.WriteString(w, `{"success":true,"result":[{"id":"2","name":"KEY"}]}`)
				return
			}
			changes++
			w.Header().Set("Location", elsewhere.URL)
			w.WriteHeader(status)
		}))
		DeferCleanup(server.Close)
		other, err := cloudflare.New(cloudflare.Options{AccountID: "a", Token: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "the-token"}), Endpoint: server.URL})
		Expect(err).NotTo(HaveOccurred())
		Expect(other.PutSecret(ctx, "s", "KEY", "two")).To(MatchError(ContainSubstring("502")))
		Expect(changes).To(Equal(1))
		status = http.StatusTemporaryRedirect
		Expect(other.PutSecret(ctx, "s", "KEY", "two")).To(MatchError(ContainSubstring("307")))
		Expect(changes).To(Equal(2))
	})

	It("finds by the whole name, on any page", func(ctx SpecContext) {
		similar := strings.TrimSuffix(strings.Repeat(`{"uuid":"x","name":"access-old"},`, 50), ",")
		answers["GET /accounts/a/d1/database#1"] = `[` + similar + `]`
		answers["GET /accounts/a/d1/database#2"] = `[{"uuid":"d","name":"access"}]`
		Expect(client.FindDatabase(ctx, "access")).To(Equal(&cloudflare.Database{ID: "d", Name: "access"}))
		Expect(client.FindDatabase(ctx, "acc")).To(BeNil())
		Expect(asked[0].Query).To(Equal(map[string][]string{"name": {"access"}, "page": {"1"}, "per_page": {"50"}}))
	})

	It("finds a zone of its own account", func(ctx SpecContext) {
		answers["GET /zones"] = `[{"id":"z","name":"example.com","status":"active"}]`
		Expect(client.FindZone(ctx, "example.com")).To(Equal(&cloudflare.Zone{ID: "z", Name: "example.com", Status: "active"}))
		Expect(asked[0].Query).To(HaveKeyWithValue("account.id", []string{"a"}))
	})

	It("creates a secret, and changes it when it is there", func(ctx SpecContext) {
		const secrets = "/accounts/a/secrets_store/stores/s/secrets"
		answers["GET /accounts/a/secrets_store/stores"] = `[]`
		answers["POST /accounts/a/secrets_store/stores"] = `{"id":"s","name":"main"}`
		answers["GET "+secrets] = `[{"id":"1","name":"KEY_OLD"}]`
		Expect(client.FindSecretStore(ctx, "main")).To(BeNil())
		Expect(client.CreateSecretStore(ctx, "main")).To(Equal(&cloudflare.SecretStore{ID: "s", Name: "main"}))
		Expect(client.PutSecret(ctx, "s", "KEY", "one")).To(Succeed())
		answers["GET "+secrets] = `[{"id":"1","name":"KEY_OLD"},{"id":"2","name":"KEY"}]`
		Expect(client.PutSecret(ctx, "s", "KEY", "two")).To(Succeed())
		Expect([]request{asked[3], asked[5]}).To(Equal([]request{
			{Line: "POST " + secrets, Query: map[string][]string{}, Body: []any{map[string]any{"name": "KEY", "value": "one", "scopes": []any{"workers"}}}},
			{Line: "PATCH " + secrets + "/2", Query: map[string][]string{}, Body: map[string]any{"value": "two"}},
		}))
	})

	It("creates a token for one zone, tries it and deletes it", func(ctx SpecContext) {
		answers["GET /accounts/a/tokens/permission_groups"] = `[{"id":"g","name":"DNS Write","scopes":["com.cloudflare.api.account.zone"]}]`
		answers["POST /accounts/a/tokens"] = `{"id":"t","name":"dns","status":"active","value":"the-new-token"}`
		answers["GET /accounts/a/tokens/verify"] = `{"id":"t","status":"active"}`
		Expect(client.ListPermissions(ctx)).To(Equal([]cloudflare.Permission{{ID: "g", Name: "DNS Write", Scopes: []string{"com.cloudflare.api.account.zone"}}}))
		Expect(client.CreateToken(ctx, cloudflare.TokenRequest{Name: "dns", Expires: time.Date(2027, 1, 2, 5, 0, 0, 0, time.FixedZone("", 7200)),
			Grants: []cloudflare.Grant{{Permissions: []string{"g"}, Resource: cloudflare.OnZone("z")}, {Permissions: []string{"h", "i"}, Resource: cloudflare.OnAccount("a")}}})).
			To(Equal(&cloudflare.Token{ID: "t", Name: "dns", Status: "active", Value: "the-new-token"}))
		Expect(client.VerifyToken(ctx)).To(Equal(&cloudflare.Token{ID: "t", Status: "active"}))
		Expect(client.DeleteToken(ctx, "t")).To(Succeed())
		Expect(asked[1].Body).To(Equal(map[string]any{"name": "dns", "expires_on": "2027-01-02T03:00:00Z", "policies": []any{
			map[string]any{"effect": "allow", "permission_groups": []any{map[string]any{"id": "g"}}, "resources": map[string]any{"com.cloudflare.api.account.zone.z": "*"}},
			map[string]any{"effect": "allow", "permission_groups": []any{map[string]any{"id": "h"}, map[string]any{"id": "i"}}, "resources": map[string]any{"com.cloudflare.api.account.a": "*"}},
		}}))
		Expect(asked[3].Line).To(Equal("DELETE /accounts/a/tokens/t"))
	})

	It("does not create a second token when it cannot tell whether there is one", func(ctx SpecContext) {
		request := cloudflare.TokenRequest{Name: "dns", Expires: time.Now(), Grants: []cloudflare.Grant{{Permissions: []string{"g"}, Resource: cloudflare.OnZone("z")}}}
		statuses = []int{http.StatusBadGateway}
		_, err := client.CreateToken(ctx, request)
		Expect(err).To(MatchError(ContainSubstring("502")))
		Expect(asked).To(HaveLen(1))
		answers["POST /accounts/a/tokens"] = `{"id":"t"}`
		_, err = client.CreateToken(ctx, request)
		Expect(err).To(MatchError(ContainSubstring("there may be one now")))
	})

	DescribeTable("asks for no token that says too little", func(ctx SpecContext, change func(*cloudflare.TokenRequest)) {
		request := cloudflare.TokenRequest{Name: "dns", Expires: time.Now(), Grants: []cloudflare.Grant{{Permissions: []string{"g"}, Resource: cloudflare.OnZone("z")}}}
		change(&request)
		_, err := client.CreateToken(ctx, request)
		Expect(err).To(HaveOccurred())
		Expect(client.DeleteToken(ctx, "")).NotTo(Succeed())
		Expect(asked).To(BeEmpty())
	},
		Entry("without a name", func(r *cloudflare.TokenRequest) { r.Name = "" }),
		Entry("without an end", func(r *cloudflare.TokenRequest) { r.Expires = time.Time{} }),
		Entry("without a grant", func(r *cloudflare.TokenRequest) { r.Grants = nil }),
		Entry("without a permission", func(r *cloudflare.TokenRequest) { r.Grants[0].Permissions = nil }),
		Entry("without a resource", func(r *cloudflare.TokenRequest) { r.Grants[0].Resource = "" }),
	)

	It("finds a domain, and the Worker that it serves", func(ctx SpecContext) {
		answers["GET /accounts/a/workers/domains"] = `[{"id":"1","hostname":"old.ai.example.com","service":"other"},{"id":"2","hostname":"ai.example.com","service":"gateway","zone_id":"z","zone_name":"example.com","enabled":true}]`
		Expect(client.FindDomain(ctx, "AI.example.com")).To(Equal(&cloudflare.Domain{ID: "2", Hostname: "ai.example.com", Worker: "gateway", ZoneID: "z", ZoneName: "example.com"}))
		Expect(client.FindDomain(ctx, "none.example.com")).To(BeNil())
		Expect(asked).To(Equal([]request{
			{Line: "GET /accounts/a/workers/domains", Query: map[string][]string{"hostname": {"AI.example.com"}}},
			{Line: "GET /accounts/a/workers/domains", Query: map[string][]string{"hostname": {"none.example.com"}}},
		}))
	})

	const secretsPath = "/accounts/a/secrets_store/stores/s/secrets"
	deletions := map[string]struct {
		line   string
		delete func(SpecContext) error
	}{
		"a Worker": {"DELETE /accounts/a/workers/workers/gateway", func(ctx SpecContext) error { return client.DeleteWorker(ctx, "gateway") }},
		"a domain": {"DELETE /accounts/a/workers/domains/2", func(ctx SpecContext) error { return client.DeleteDomain(ctx, "2") }},
		"a secret": {"DELETE " + secretsPath + "/2", func(ctx SpecContext) error { return client.DeleteSecret(ctx, "s", "KEY") }},
	}
	for name, deletion := range deletions {
		Describe("deleting "+name, func() {
			last := func() request { return asked[len(asked)-1] }
			// refuse makes the deletion itself fail, and not what is asked before it.
			var refuse func(status, code int)
			BeforeEach(func() {
				answers["GET "+secretsPath] = `[{"id":"1","name":"KEY_OLD"},{"id":"2","name":"KEY"}]`
				refuse = func(status, code int) { refusals[deletion.line] = refusal{status, code} }
			})

			It("asks for that and no more", func(ctx SpecContext) {
				Expect(deletion.delete(ctx)).To(Succeed())
				Expect(last()).To(Equal(request{Line: deletion.line, Query: map[string][]string{}}))
			})

			It("is done when it is gone already", func(ctx SpecContext) {
				refuse(http.StatusNotFound, 10007)
				Expect(deletion.delete(ctx)).To(Succeed())
				Expect(last().Line).To(Equal(deletion.line))
			})

			It("says when it was refused, or asked in the wrong place", func(ctx SpecContext) {
				refuse(http.StatusForbidden, 10000)
				Expect(deletion.delete(ctx)).To(Equal(&cloudflare.APIError{StatusCode: 403, Code: 10000, Message: "no"}))
				refuse(http.StatusNotFound, 7003)
				Expect(deletion.delete(ctx)).To(Equal(&cloudflare.APIError{StatusCode: 404, Code: 7003, Message: "no"}))
			})
		})
	}

	It("deletes no secret that is not there, and nothing without a name", func(ctx SpecContext) {
		answers["GET "+secretsPath] = `[{"id":"1","name":"KEY_OLD"}]`
		Expect(client.DeleteSecret(ctx, "s", "KEY")).To(Succeed())
		Expect(asked).To(HaveExactElements(HaveField("Line", "GET "+secretsPath)))
		Expect(client.DeleteWorker(ctx, "")).NotTo(Succeed())
		Expect(client.DeleteDomain(ctx, "")).NotTo(Succeed())
		Expect(asked).To(HaveLen(1))
	})

	It("says what is missing", func(ctx SpecContext) {
		statuses = []int{http.StatusNotFound}
		_, err := client.GetWorker(ctx, "broker")
		Expect(cloudflare.IsNotFound(err)).To(BeTrue())
		Expect(err).To(Equal(&cloudflare.APIError{StatusCode: 404, Code: 10007, Message: "no"}))
	})

	It("repeats a read, and SQL only when it was turned away", func(ctx SpecContext) {
		answers["GET /accounts/a/workers/workers/broker"] = `{"id":"w"}`
		statuses = []int{http.StatusServiceUnavailable}
		_, err := client.GetWorker(ctx, "broker")
		Expect(err).NotTo(HaveOccurred())
		statuses = []int{http.StatusTooManyRequests}
		Expect(client.Exec(ctx, "d", "INSERT")).To(Succeed())
		Expect(asked).To(HaveLen(4))
		statuses = []int{http.StatusBadGateway}
		Expect(client.Exec(ctx, "d", "INSERT")).To(MatchError(ContainSubstring("502")))
		Expect(asked).To(HaveLen(5))
	})

	It("needs an account, a token and an address", func() {
		token := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "x"})
		for i, wrong := range []cloudflare.Options{{Token: token}, {AccountID: "a"}, {AccountID: "a", Token: token, Endpoint: "api.example.com"}, {AccountID: "a", Token: token, Endpoint: "http://api.example.com"}} {
			_, err := cloudflare.New(wrong)
			Expect(err).To(HaveOccurred(), fmt.Sprint(i))
		}
	})
})
