package temporary

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	authenticationv1 "k8s.io/api/authentication/v1"
	"k8s.io/client-go/kubernetes/scheme"

	"github.com/flanksource/commons-db/connection/plugin"
	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
)

func TestTemporary(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Temporary credentials")
}

func resolving(ctx context.Context, connections map[string]models.Connection) dbcontext.Context {
	return dbcontext.NewContext(ctx).WithConnectionResolver(func(_ dbcontext.Context, reference string) (*models.Connection, error) {
		connection, ok := connections[strings.TrimPrefix(reference, "connection://")]
		if !ok {
			return nil, nil
		}
		return &connection, nil
	})
}

var _ = Describe("minting", func() {
	now := time.Unix(1_800_000_000, 0)
	var released []string
	var asked time.Duration
	var issued time.Duration // what the issuer gives; 0 is what it is asked for
	BeforeEach(func() { released, asked, issued = nil, 0, 0 })

	minter := func(shortest, longest time.Duration) *Minter {
		return &Minter{Now: func() time.Time { return now }, types: map[string]minting{"vault": {min: shortest, max: longest,
			mint: func(_ dbcontext.Context, _ *models.Connection, ttl time.Duration, scope json.RawMessage) (*Credential, error) {
				if _, err := decodeScope[struct{ Role string }](scope); err != nil {
					return nil, err
				}
				if asked = ttl; issued != 0 {
					ttl = issued
				}
				return &Credential{Connection: &models.Connection{Password: "minted"}, ExpiresAt: now.Add(ttl),
					release: func(context.Context) error { released = append(released, "minted"); return nil }}, nil
			}}}}
	}
	connections := map[string]models.Connection{
		"vault": {Name: "vault", Type: "vault", Password: "stored"},
		"mssql": {Name: "mssql", Type: "sql_server", Password: "stored"},
	}

	DescribeTable("asks for as long as the command needs, within the type's limits", func(ctx SpecContext, needed, ttl, expected time.Duration) {
		credential, err := minter(10*time.Minute, time.Hour).Request(resolving(ctx, connections), Request{Reference: "connection://vault", Needed: needed, TTL: ttl})
		Expect(err).NotTo(HaveOccurred())
		Expect(asked).To(Equal(expected))
		Expect(credential.Connection).To(HaveValue(And(HaveField("Name", "vault"), HaveField("Type", "vault"), HaveField("Password", "minted"),
			HaveField("ExpiresAt", HaveValue(Equal(now.Add(expected)))))))
	},
		Entry("the least there is", 5*time.Minute, time.Duration(0), 10*time.Minute),
		Entry("and a margin", 30*time.Minute, time.Duration(0), 32*time.Minute),
		Entry("exactly the ttl", 5*time.Minute, 20*time.Minute, 20*time.Minute),
		Entry("the least, when its holder renews it", time.Duration(0), time.Duration(0), 10*time.Minute),
	)

	DescribeTable("refuses, never answering with the stored credential", func(ctx SpecContext, request Request, expected string) {
		credential, err := minter(10*time.Minute, time.Hour).Request(resolving(ctx, connections), request)
		Expect(err).To(MatchError(ContainSubstring(expected)))
		Expect(credential).To(BeNil())
	},
		Entry("a ttl out of range", Request{Reference: "connection://vault", TTL: 2 * time.Hour}, "lasts between 10m0s and 1h0m0s"),
		Entry("a type nothing mints", Request{Reference: "connection://mssql"}, "nothing can mint one for a sql_server connection (only for vault)"),
		Entry("a scope it does not know", Request{Reference: "connection://vault", Scope: json.RawMessage(`{"roel":"x"}`)}, `unknown field "roel"`),
		Entry("an unknown connection", Request{Reference: "connection://nowhere"}, "not found"),
	)

	It("refuses a ttl when the issuer gives no choice", func(ctx SpecContext) {
		_, err := minter(time.Hour, time.Hour).Request(resolving(ctx, connections), Request{Reference: "connection://vault", TTL: 30 * time.Minute})
		Expect(err).To(MatchError(ContainSubstring("always lasts 1h0m0s: leave ttl out")))
	})

	DescribeTable("releases one that would end before the command", func(ctx SpecContext, needed, gives time.Duration) {
		issued = gives
		_, err := minter(10*time.Minute, time.Hour).Request(resolving(ctx, connections), Request{Reference: "connection://vault", Needed: needed})
		Expect(err).To(MatchError(And(ContainSubstring("lasts "+gives.String()), ContainSubstring("use mode: proxied"))))
		Expect(released).To(Equal([]string{"minted"}))
	},
		Entry("since the type lasts no longer", 2*time.Hour, time.Hour),
		Entry("since the issuer gave less than asked", 20*time.Minute, 15*time.Minute),
	)

	It("releases once", func(ctx SpecContext) {
		credential, err := minter(10*time.Minute, time.Hour).Request(resolving(ctx, connections), Request{Reference: "connection://vault"})
		Expect(err).NotTo(HaveOccurred())
		Expect(credential.Revocable()).To(BeTrue())
		Expect(credential.Release(ctx)).To(Succeed())
		Expect(credential.Release(ctx)).To(Succeed())
		Expect(released).To(HaveLen(1))
		var none *Credential
		Expect(none.Release(ctx)).To(Succeed())
	})

	It("allows for the time a credential takes to be issued", func(ctx SpecContext) {
		slow := minter(10*time.Minute, time.Hour)
		at := now
		slow.Now = func() time.Time { at = at.Add(20 * time.Second); return at }
		credential, err := slow.Request(resolving(ctx, connections), Request{Reference: "connection://vault", Needed: 30 * time.Minute})
		Expect(err).NotTo(HaveOccurred())
		Expect(credential.Usable(now, 31*time.Minute)).To(BeTrue())
		Expect(credential.Usable(now, 32*time.Minute)).To(BeFalse())
	})

	It("refuses, and releases, one that lasts less than the ttl asks for", func(ctx SpecContext) {
		issued = 10 * time.Minute
		_, err := minter(10*time.Minute, time.Hour).Request(resolving(ctx, connections), Request{Reference: "connection://vault", Needed: 5 * time.Minute, TTL: 20 * time.Minute})
		Expect(err).To(MatchError(ContainSubstring("lasts 10m0s, and ttl asks for 20m0s")))
		Expect(released).To(Equal([]string{"minted"}))
	})

	It("can be released again after that failed", func(ctx SpecContext) {
		outcomes := []error{errors.New("503"), nil}
		credential := &Credential{release: func(context.Context) error { outcome := outcomes[0]; outcomes = outcomes[1:]; return outcome }}
		Expect(credential.Release(ctx)).To(MatchError("503"))
		Expect(credential.Revocable()).To(BeTrue())
		Expect(credential.Release(ctx)).To(Succeed())
		Expect(outcomes).To(BeEmpty())
	})

	It("refuses a google user's login, whose token it cannot narrow", func(ctx SpecContext) {
		stored := map[string]models.Connection{"gcp": {Name: "gcp", Type: models.ConnectionTypeGCP, Certificate: `{"type":"authorized_user","client_id":"id","client_secret":"cs","refresh_token":"rt"}`}}
		_, err := (&Minter{}).Request(resolving(ctx, stored), Request{Reference: "connection://gcp", Scope: json.RawMessage(`{"scopes":["https://www.googleapis.com/auth/logging.read"]}`)})
		Expect(err).To(MatchError(ContainSubstring("store a service account key")))
	})

	It("stops asking google for a token when its caller does", func(ctx SpecContext) {
		asking, done := make(chan struct{}), make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { close(asking); <-done }))
		DeferCleanup(server.Close)
		DeferCleanup(func() { close(done) })
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		Expect(err).NotTo(HaveOccurred())
		account, err := json.Marshal(map[string]string{"type": "service_account", "client_email": "reader@example.com", "token_uri": server.URL,
			"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))})
		Expect(err).NotTo(HaveOccurred())
		caller, cancel := context.WithCancel(ctx)
		go func() { <-asking; cancel() }()
		_, err = (&Minter{}).Request(resolving(caller, map[string]models.Connection{"gcp": {Name: "gcp", Type: models.ConnectionTypeGCP, Certificate: string(account)}}), Request{Reference: "connection://gcp"})
		Expect(err).To(MatchError(ContainSubstring(context.Canceled.Error())))
	}, SpecTimeout(10*time.Second))

	It("mints a kubeconfig that holds only the service account's token", func(ctx SpecContext) {
		now := time.Now().UTC().Truncate(time.Second)
		var attempts atomic.Int32
		var path, login string
		var asked authenticationv1.TokenRequest
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if attempts.Add(1) == 1 {
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			raw, _ := io.ReadAll(r.Body)
			path, login = r.URL.Path, r.Header.Get("Authorization")
			if _, _, err := scheme.Codecs.UniversalDeserializer().Decode(raw, nil, &asked); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "authentication.k8s.io/v1", "kind": "TokenRequest",
				"status": map[string]any{"token": "reader-token", "expirationTimestamp": now.Add(10 * time.Minute).UTC().Format(time.RFC3339)}})
		}))
		DeferCleanup(server.Close)
		stored := map[string]models.Connection{"k8s": {Name: "k8s", Type: "kubernetes", Certificate: `{apiVersion: v1, kind: Config, current-context: a,
contexts: [{name: a, context: {cluster: c, user: u}}], clusters: [{name: c, cluster: {server: "` + server.URL + `", insecure-skip-tls-verify: true}}], users: [{name: u, user: {token: admin-token}}]}`}}
		real := &Minter{Now: func() time.Time { return now }}
		_, err := real.Request(resolving(ctx, stored), Request{Reference: "connection://k8s"})
		Expect(err).To(MatchError(ContainSubstring("set scope.serviceAccount and scope.namespace")))
		credential, err := real.Request(resolving(ctx, stored), Request{Reference: "connection://k8s", Needed: time.Minute, Scope: json.RawMessage(`{"serviceAccount":"reader","namespace":"uat"}`)})
		Expect(err).NotTo(HaveOccurred())
		Expect(path).To(Equal("/api/v1/namespaces/uat/serviceaccounts/reader/token"))
		Expect(attempts.Load()).To(Equal(int32(2)))
		Expect(asked.Spec.ExpirationSeconds).To(HaveValue(BeEquivalentTo(600)))
		Expect(login).To(Equal("Bearer admin-token"))
		Expect(credential.Connection.Certificate).To(And(ContainSubstring("reader-token"), ContainSubstring(server.URL), Not(ContainSubstring("admin-token"))))
		Expect(credential.Revocable()).To(BeFalse())
	})

	It("needs a role for aws", func(ctx SpecContext) {
		stored := map[string]models.Connection{"aws": {Name: "aws", Type: "aws", Username: "AKIAEXAMPLE", Password: "secret", Properties: map[string]string{"region": "eu-west-1"}}}
		_, err := (&Minter{}).Request(resolving(ctx, stored), Request{Reference: "connection://aws"})
		Expect(err).To(MatchError(ContainSubstring("set scope.role, or assumeRole on the connection")))
		_, err = (&Minter{}).Request(resolving(ctx, stored), Request{Reference: "connection://aws", Scope: json.RawMessage(`{"policy":{}}`)})
		Expect(err).To(MatchError(ContainSubstring(`unknown field "policy"`)), "a narrowing it cannot apply is not ignored")
	})

	It("says a plugin's child is minted by its own type", func(ctx SpecContext) {
		_, err := (&Minter{}).Request(resolving(ctx, map[string]models.Connection{"acme/uat/db": {Type: "sql_server"}}), Request{Reference: "connection://acme/uat/db"})
		Expect(plugin.ReasonOf(err)).To(Equal(plugin.ReasonUnsupported))
	})
})
