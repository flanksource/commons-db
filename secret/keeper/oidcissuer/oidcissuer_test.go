package oidcissuer_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/secret/keeper"
	"github.com/flanksource/commons-db/secret/keeper/jwtissuer"
	"github.com/flanksource/commons-db/secret/keeper/oidcissuer"
)

func TestOIDCIssuer(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "OIDC issuer")
}

func must[T any](value T, err error) T {
	GinkgoHelper()
	Expect(err).NotTo(HaveOccurred())
	return value
}

var _ = Describe("an issuer that asks an OpenID Connect provider", func() {
	ctx := context.Background()
	key := must(ecdsa.GenerateKey(elliptic.P256(), rand.Reader))
	var (
		server *httptest.Server
		asked  url.Values
		basic  [2]string
		answer func(w http.ResponseWriter, claims jwt.MapClaims)
		claims jwt.MapClaims
	)
	give := func(w http.ResponseWriter, claims jwt.MapClaims) {
		value, _ := jwt.NewWithClaims(jwt.SigningMethodES256, claims).SignedString(key)
		_ = json.NewEncoder(w).Encode(map[string]string{"access_token": value})
	}
	BeforeEach(func() {
		answer, claims, asked, basic = give, jwt.MapClaims{}, nil, [2]string{}
		mux := http.NewServeMux()
		mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]string{"issuer": server.URL, "token_endpoint": server.URL + "/token"})
		})
		mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			asked = r.PostForm
			basic[0], basic[1], _ = r.BasicAuth()
			all := jwt.MapClaims{"iss": server.URL, "sub": "client", "aud": r.PostForm.Get("audience"), "exp": time.Now().Add(time.Hour).Unix()}
			for name, value := range claims {
				all[name] = value
			}
			answer(w, all)
		})
		server = httptest.NewServer(mux)
		DeferCleanup(server.Close)
	})
	request := keeper.TokenRequest{Audience: "vault"}

	It("is a client with a secret", func() {
		token := must(must(oidcissuer.New(oidcissuer.Options{Issuer: server.URL, ClientID: "a:b", ClientSecret: "p&q", Scopes: []string{"read", "write"}})).Issue(ctx, request))
		Expect(token.ExpiresAt).To(BeTemporally("~", time.Now().Add(time.Hour), 5*time.Second))
		Expect(asked).To(Equal(url.Values{"grant_type": {"client_credentials"}, "audience": {"vault"}, "scope": {"read write"}}))
		Expect(basic).To(Equal([2]string{"a%3Ab", "p%26q"}))
	})

	It("is a client that proves itself with a key, and has no secret", func() {
		assertion := must(jwtissuer.New(jwtissuer.Options{Issuer: "client", Signer: jwtissuer.FromKey(key)}))
		must(must(oidcissuer.New(oidcissuer.Options{Issuer: server.URL, ClientID: "client", Assertion: assertion})).Issue(ctx, request))
		_, err := jwt.Parse(asked.Get("client_assertion"), func(*jwt.Token) (any, error) { return key.Public(), nil }, jwt.WithIssuer("client"), jwt.WithSubject("client"), jwt.WithAudience(server.URL+"/token"))
		Expect(err).NotTo(HaveOccurred())
		Expect(asked.Get("client_id")).To(Equal("client"))
	})

	It("trades another token", func() {
		must(must(oidcissuer.New(oidcissuer.Options{Issuer: server.URL, Exchange: func(context.Context) (string, error) { return "the.other.one", nil }})).Issue(ctx, request))
		Expect(asked).To(Equal(url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:token-exchange"}, "audience": {"vault"}, "subject_token": {"the.other.one"}, "subject_token_type": {"urn:ietf:params:oauth:token-type:jwt"}}))
	})

	DescribeTable("gives nothing else than was asked for", func(change jwt.MapClaims, request keeper.TokenRequest, why string) {
		claims = change
		_, err := must(oidcissuer.New(oidcissuer.Options{Issuer: server.URL, ClientID: "client", ClientSecret: "s"})).Issue(ctx, request)
		Expect(err).To(MatchError(ContainSubstring(why)))
	},
		Entry("another audience", jwt.MapClaims{"aud": "account"}, request, `it is for ["account"], and not for "vault"`),
		Entry("another issuer", jwt.MapClaims{"iss": "https://other.example.com"}, request, "it is of issuer"),
		Entry("one that is over", jwt.MapClaims{"exp": 1}, request, "it is over"),
		Entry("one that lasts too long", nil, keeper.TokenRequest{Audience: "vault", Lifetime: 5 * time.Minute}, "and may last 5m0s"),
		Entry("a subject, which the provider decides", nil, keeper.TokenRequest{Audience: "vault", Subject: "somebody"}, "decides the subject"),
		Entry("no audience", nil, keeper.TokenRequest{}, "needs an audience"),
	)

	It("refuses a token that does not say who it is for", func() {
		answer = func(w http.ResponseWriter, _ jwt.MapClaims) { _, _ = w.Write([]byte(`{"access_token":"opaque"}`)) }
		_, err := must(oidcissuer.New(oidcissuer.Options{Issuer: server.URL, ClientID: "client", ClientSecret: "s"})).Issue(ctx, request)
		Expect(err).To(MatchError(ContainSubstring("it is not a JWT")))
		Expect(err).NotTo(MatchError(ContainSubstring("opaque")))
	})

	It("trades a token for an access token that is no JWT", func() {
		body := `{"access_token":"opaque","expires_in":300}`
		answer = func(w http.ResponseWriter, _ jwt.MapClaims) { _, _ = w.Write([]byte(body)) }
		issuer := must(oidcissuer.New(oidcissuer.Options{Issuer: server.URL, Exchange: func(context.Context) (string, error) { return "the.other.one", nil }}))
		token := must(issuer.AccessToken(ctx, ""))
		Expect(token.Value).To(Equal("opaque"))
		Expect(token.ExpiresAt).To(BeTemporally("~", time.Now().Add(5*time.Minute), 5*time.Second))
		Expect(asked).NotTo(HaveKey("audience"))
		body = `{"access_token":"opaque","expires_in":"300"}`
		must(issuer.AccessToken(ctx, "orders"))
		Expect(asked.Get("audience")).To(Equal("orders"))

		body = `{"access_token":"opaque"}`
		_, err := issuer.AccessToken(ctx, "orders")
		Expect(err).To(MatchError(And(ContainSubstring("does not say how long"), Not(ContainSubstring("opaque")))))
	})

	It("says what the provider refused by its code alone", func() {
		answer = func(w http.ResponseWriter, _ jwt.MapClaims) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_client","error_description":"secret s3cret is wrong"}`))
		}
		_, err := must(oidcissuer.New(oidcissuer.Options{Issuer: server.URL, ClientID: "client", ClientSecret: "s3cret"})).Issue(ctx, request)
		Expect(err).To(MatchError(And(ContainSubstring("status 400 invalid_client"), Not(ContainSubstring("s3cret")))))
	})

	It("does not take its secret somewhere else", func() {
		answer = func(w http.ResponseWriter, _ jwt.MapClaims) {
			w.Header().Set("Location", "https://other.example.com")
			w.WriteHeader(http.StatusTemporaryRedirect)
		}
		_, err := must(oidcissuer.New(oidcissuer.Options{Issuer: server.URL, ClientID: "client", ClientSecret: "s"})).Issue(ctx, request)
		Expect(err).To(MatchError(ContainSubstring("status 307")))
	})

	DescribeTable("refuses options that cannot work", func(options oidcissuer.Options, why string) {
		_, err := oidcissuer.New(options)
		Expect(err).To(MatchError(ContainSubstring(why)))
	},
		Entry("plain http elsewhere", oidcissuer.Options{Issuer: "http://id.example.com", ClientID: "c", ClientSecret: "s"}, "https addresses"),
		Entry("nothing to prove who asks", oidcissuer.Options{Issuer: "https://id.example.com", ClientID: "c"}, "needs a client secret, an assertion, or a token"),
		Entry("a secret of nobody", oidcissuer.Options{Issuer: "https://id.example.com", ClientSecret: "s"}, "needs an ID"),
	)
})
