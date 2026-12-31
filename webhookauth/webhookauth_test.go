package webhookauth_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/goccy/go-yaml"
	"github.com/golang-jwt/jwt/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/types"
	"github.com/flanksource/commons-db/webhookauth"
)

func TestWebhookAuth(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Webhook authentication")
}

const body = `{"action":"completed"}`

func resolve(value types.EnvVar) (string, error) {
	if value.ValueFrom != nil {
		return "", errors.New("the secret store is down")
	}
	return value.ValueStatic, nil
}

func secret(value string) types.EnvVar { return types.EnvVar{ValueStatic: value} }

func post(headers map[string]string) *http.Request {
	request := httptest.NewRequest(http.MethodPost, "/webhooks/deploys", strings.NewReader(body))
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	return request
}

func mac(key []byte, text string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(text))
	return h.Sum(nil)
}

func svix(prefix string, key []byte, at time.Time) map[string]string {
	signature := base64.StdEncoding.EncodeToString(mac(key, fmt.Sprintf("msg_1.%d.%s", at.Unix(), body)))
	return map[string]string{prefix + "-id": "msg_1", prefix + "-timestamp": fmt.Sprint(at.Unix()), prefix + "-signature": "v1,b3RoZXI= v1," + signature}
}

func verify(auth webhookauth.Auth, request *http.Request) ([]byte, error) {
	GinkgoHelper()
	verifier, err := webhookauth.New(auth, webhookauth.Options{Resolve: resolve})
	Expect(err).NotTo(HaveOccurred())
	return verifier.Verify(httptest.NewRecorder(), request)
}

var _ = Describe("webhook authentication", func() {
	basic := webhookauth.Auth{Basic: &webhookauth.Basic{Username: secret("ci"), Password: secret("pass")}}
	github := webhookauth.Auth{Github: &webhookauth.Github{Token: secret("token")}}
	key := []byte("a signing key")
	signed := webhookauth.Auth{SVIX: &webhookauth.SVIX{Secret: secret("whsec_" + base64.StdEncoding.EncodeToString(key)), TimestampTolerance: "5m"}}
	authorization := func(user, password string) map[string]string {
		return map[string]string{"Authorization": "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password))}
	}
	hub := func(token string) map[string]string {
		return map[string]string{"X-Hub-Signature-256": "sha256=" + hex.EncodeToString(mac([]byte(token), body))}
	}

	DescribeTable("accepts a genuine request and gives its body", func(auth webhookauth.Auth, headers map[string]string) {
		read, err := verify(auth, post(headers))
		Expect(err).NotTo(HaveOccurred())
		Expect(string(read)).To(Equal(body))
	},
		Entry("basic", basic, authorization("ci", "pass")),
		Entry("github", github, hub("token")),
		Entry("svix", signed, svix("svix", key, time.Now())),
		Entry("standard webhooks", signed, svix("webhook", key, time.Now())),
	)

	DescribeTable("refuses any other as unauthorized", func(auth webhookauth.Auth, headers map[string]string) {
		_, err := verify(auth, post(headers))
		Expect(err).To(MatchError(webhookauth.ErrUnauthorized))
		Expect(webhookauth.StatusOf(err)).To(Equal(http.StatusUnauthorized))
	},
		Entry("basic without credentials", basic, nil),
		Entry("basic with another password", basic, authorization("ci", "wrong")),
		Entry("basic with another user", basic, authorization("cd", "pass")),
		Entry("github without a signature", github, nil),
		Entry("github signed with another token", github, hub("wrong")),
		Entry("svix without headers", signed, nil),
		Entry("svix signed with another key", signed, svix("svix", []byte("wrong"), time.Now())),
		Entry("svix sent too long ago", signed, svix("svix", key, time.Now().Add(-time.Hour))),
		Entry("svix sent in the future", signed, svix("svix", key, time.Now().Add(time.Hour))),
	)

	It("refuses a body past the limit", func() {
		verifier, err := webhookauth.New(github, webhookauth.Options{Resolve: resolve, MaxBytes: 4})
		Expect(err).NotTo(HaveOccurred())
		_, err = verifier.Verify(httptest.NewRecorder(), post(hub("token")))
		Expect(webhookauth.StatusOf(err)).To(Equal(http.StatusRequestEntityTooLarge))
	})

	It("does not blame the sender for a secret it cannot read", func() {
		_, err := verify(webhookauth.Auth{Github: &webhookauth.Github{Token: types.EnvVar{ValueFrom: &types.EnvVarSource{}}}}, post(hub("token")))
		Expect(err).To(MatchError(ContainSubstring("the secret store is down")))
		Expect(webhookauth.StatusOf(err)).To(Equal(http.StatusInternalServerError))
	})

	It("refuses an empty secret, which anyone could sign with", func() {
		_, err := verify(webhookauth.Auth{Github: &webhookauth.Github{}}, post(hub("")))
		Expect(err).To(MatchError(ContainSubstring("is empty")))
		Expect(webhookauth.StatusOf(err)).To(Equal(http.StatusInternalServerError))
	})

	DescribeTable("needs exactly one method", func(auth webhookauth.Auth, message string) {
		_, err := webhookauth.New(auth, webhookauth.Options{Resolve: resolve})
		Expect(err).To(MatchError(ContainSubstring(message)))
	},
		Entry("none", webhookauth.Auth{}, "exactly one of"),
		Entry("two", webhookauth.Auth{Basic: basic.Basic, Github: github.Github}, "exactly one of"),
		Entry("a tolerance that is not a duration", webhookauth.Auth{SVIX: &webhookauth.SVIX{TimestampTolerance: "soon"}}, "verifyTimestamp"),
		Entry("a jwksUri that is not a URL", webhookauth.Auth{JWT: &webhookauth.JWT{JWKSURI: "keys"}}, "jwksUri"),
		Entry("a jwt from any issuer", webhookauth.Auth{JWT: &webhookauth.JWT{JWKSURI: "https://id.example.com/keys", Audience: "deploys"}}, "jwt.issuer"),
		Entry("a jwt for any audience", webhookauth.Auth{JWT: &webhookauth.JWT{JWKSURI: "https://id.example.com/keys", Issuer: "https://id.example.com"}}, "jwt.audience"),
	)

	Describe("jwt", func() {
		var (
			private *ecdsa.PrivateKey
			auth    webhookauth.Auth
			fetches int
			kid     string
		)
		BeforeEach(func() {
			var err error
			private, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			Expect(err).NotTo(HaveOccurred())
			fetches, kid = 0, "one"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				fetches++
				_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: private.Public(), KeyID: kid, Algorithm: "ES256", Use: "sig"}}})
			}))
			DeferCleanup(server.Close)
			auth = webhookauth.Auth{JWT: &webhookauth.JWT{JWKSURI: server.URL, Issuer: "https://id.example.com", Audience: "deploys"}}
		})
		claim := func(method jwt.SigningMethod, signing any, id string, claims jwt.RegisteredClaims) map[string]string {
			GinkgoHelper()
			unsigned := jwt.NewWithClaims(method, claims)
			unsigned.Header["kid"] = id
			text, err := unsigned.SignedString(signing)
			Expect(err).NotTo(HaveOccurred())
			return map[string]string{"Authorization": "Bearer " + text}
		}
		token := func(method jwt.SigningMethod, signing any, id string, expires time.Time) map[string]string {
			GinkgoHelper()
			return claim(method, signing, id, jwt.RegisteredClaims{
				Issuer: "https://id.example.com", Audience: jwt.ClaimStrings{"other", "deploys"}, ExpiresAt: jwt.NewNumericDate(expires),
			})
		}

		DescribeTable("refuses a token of a published key", func(claims jwt.RegisteredClaims) {
			_, err := verify(auth, post(claim(jwt.SigningMethodES256, private, "one", claims)))
			Expect(err).To(MatchError(webhookauth.ErrUnauthorized))
		},
			Entry("for another audience", jwt.RegisteredClaims{Issuer: "https://id.example.com", Audience: jwt.ClaimStrings{"other"}, ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))}),
			Entry("from another issuer", jwt.RegisteredClaims{Issuer: "https://other.example.com", Audience: jwt.ClaimStrings{"deploys"}, ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))}),
			Entry("that names neither", jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))}),
			Entry("that never expires", jwt.RegisteredClaims{Issuer: "https://id.example.com", Audience: jwt.ClaimStrings{"deploys"}}),
		)

		It("accepts tokens of a published key, fetching the keys once", func() {
			verifier, err := webhookauth.New(auth, webhookauth.Options{Resolve: resolve})
			Expect(err).NotTo(HaveOccurred())
			for range 3 {
				read, err := verifier.Verify(httptest.NewRecorder(), post(token(jwt.SigningMethodES256, private, "one", time.Now().Add(time.Hour))))
				Expect(err).NotTo(HaveOccurred())
				Expect(string(read)).To(Equal(body))
			}
			Expect(fetches).To(Equal(1))
		})

		It("refuses an expired token, an unknown key and a symmetric signature", func() {
			later := time.Now().Add(time.Hour)
			for _, headers := range []map[string]string{
				nil,
				token(jwt.SigningMethodES256, private, "one", time.Now().Add(-time.Hour)),
				token(jwt.SigningMethodES256, private, "two", later),
				token(jwt.SigningMethodHS256, []byte("guess"), "one", later),
				token(jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType, "one", later),
			} {
				_, err := verify(auth, post(headers))
				Expect(err).To(MatchError(webhookauth.ErrUnauthorized))
			}
		})

		It("does not blame the sender when the keys cannot be fetched", func() {
			auth.JWT.JWKSURI = "http://127.0.0.1:1/keys"
			_, err := verify(auth, post(token(jwt.SigningMethodES256, private, "one", time.Now().Add(time.Hour))))
			Expect(err).To(HaveOccurred())
			Expect(webhookauth.StatusOf(err)).To(Equal(http.StatusInternalServerError))
		})
	})

	DescribeTable("reads the shape of a Mission Control playbook", func(decode func([]byte, any) error, text string) {
		var auth webhookauth.Auth
		Expect(decode([]byte(text), &auth)).To(Succeed())
		Expect(auth).To(Equal(webhookauth.Auth{SVIX: &webhookauth.SVIX{Secret: secret("s"), TimestampTolerance: "5m"}}))
	},
		Entry("from YAML", yaml.Unmarshal, "svix:\n  secret:\n    value: s\n  verifyTimestamp: 5m\n"),
		Entry("from JSON", json.Unmarshal, `{"svix":{"secret":{"value":"s"},"verifyTimestamp":"5m"}}`),
	)
})
