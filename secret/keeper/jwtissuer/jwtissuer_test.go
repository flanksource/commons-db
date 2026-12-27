package jwtissuer_test

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/secret/keeper"
	"github.com/flanksource/commons-db/secret/keeper/jwtissuer"
)

func TestJWTIssuer(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "JWT issuer")
}

func must[T any](value T, err error) T {
	GinkgoHelper()
	Expect(err).NotTo(HaveOccurred())
	return value
}

const address = "https://tokens.example.com/acme"

// published checks a token as somebody would who only has the issuer's address.
func published(issuer *jwtissuer.Issuer, value string) (jwt.MapClaims, error) {
	GinkgoHelper()
	handler := must(issuer.Handler())
	read := func(path string, into any) {
		GinkgoHelper()
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, httptest.NewRequest(http.MethodGet, address+path, nil))
		Expect(answer.Code).To(Equal(http.StatusOK))
		Expect(json.Unmarshal(answer.Body.Bytes(), into)).To(Succeed())
	}
	var configuration struct {
		Issuer     string   `json:"issuer"`
		Keys       string   `json:"jwks_uri"`
		Algorithms []string `json:"id_token_signing_alg_values_supported"`
	}
	read(jwtissuer.ConfigurationPath, &configuration)
	Expect([]string{configuration.Issuer, configuration.Keys}).To(Equal([]string{address, address + jwtissuer.KeysPath}))
	var set struct{ Keys []jwtissuer.Key }
	read(jwtissuer.KeysPath, &set)
	number := func(text string) *big.Int {
		return new(big.Int).SetBytes(must(base64.RawURLEncoding.DecodeString(text)))
	}
	claims := jwt.MapClaims{}
	_, err := jwt.ParseWithClaims(value, claims, func(token *jwt.Token) (any, error) {
		for _, key := range set.Keys {
			if key.ID != token.Header["kid"] {
				continue
			}
			if key.Type == "RSA" {
				return &rsa.PublicKey{N: number(key.N), E: int(number(key.E).Int64())}, nil
			}
			return &ecdsa.PublicKey{Curve: elliptic.P256(), X: number(key.X), Y: number(key.Y)}, nil //nolint:staticcheck // as others read a JWK
		}
		return nil, fmt.Errorf("no key %v", token.Header["kid"])
	}, jwt.WithIssuer(address), jwt.WithAudience("sts.amazonaws.com"), jwt.WithExpirationRequired(), jwt.WithValidMethods(configuration.Algorithms))
	return claims, err
}

// swapped is a signer whose key is not the one that it says.
type swapped struct {
	jwtissuer.Signer
	says crypto.PublicKey
}

func (s swapped) Public() crypto.PublicKey { return s.says }

type broken struct{ jwtissuer.Signer }

func (broken) Sign(context.Context, []byte) ([]byte, error) {
	return nil, errors.New("AccessDeniedException")
}

var _ = Describe("an issuer that signs with a key", func() {
	ctx := context.Background()
	p256 := must(ecdsa.GenerateKey(elliptic.P256(), rand.Reader))
	rsa2048 := must(rsa.GenerateKey(rand.Reader, 2048))
	request := keeper.TokenRequest{Subject: "deploy", Audience: "sts.amazonaws.com", Lifetime: 10 * time.Minute, Claims: map[string]any{"groups": []string{"ops"}}}

	DescribeTable("gives tokens that others can check by its published keys", func(key crypto.Signer) {
		issuer := must(jwtissuer.New(jwtissuer.Options{Issuer: address, Signer: jwtissuer.FromKey(key)}))
		// ECDSA signatures differ in length, and a JWT's never do.
		for range 50 {
			token := must(issuer.Issue(ctx, request))
			Expect(token.ExpiresAt).To(BeTemporally("~", time.Now().Add(10*time.Minute), 5*time.Second))
			claims, err := published(issuer, token.Value)
			Expect(err).NotTo(HaveOccurred())
			Expect(claims).To(And(HaveKeyWithValue("sub", "deploy"), HaveKeyWithValue("groups", ConsistOf("ops")), HaveKeyWithValue("exp", BeEquivalentTo(token.ExpiresAt.Unix())), HaveKey("jti")))
		}
	}, Entry("RSA", rsa2048), Entry("P-256", p256))

	It("publishes the next key before it signs with it", func() {
		before := must(jwtissuer.New(jwtissuer.Options{Issuer: address, Signer: jwtissuer.FromKey(rsa2048), Others: []crypto.PublicKey{p256.Public()}}))
		after := must(jwtissuer.New(jwtissuer.Options{Issuer: address, Signer: jwtissuer.FromKey(p256), Others: []crypto.PublicKey{rsa2048.Public()}}))
		for _, pair := range [][2]*jwtissuer.Issuer{{before, after}, {after, before}} {
			_, err := published(pair[1], must(pair[0].Issue(ctx, request)).Value)
			Expect(err).NotTo(HaveOccurred())
		}
	})

	DescribeTable("refuses what it cannot say, and does not leave it out", func(change func(*keeper.TokenRequest), why string) {
		changed := request
		change(&changed)
		_, err := must(jwtissuer.New(jwtissuer.Options{Issuer: address, Signer: jwtissuer.FromKey(p256)})).Issue(ctx, changed)
		Expect(err).To(MatchError(ContainSubstring(why)))
	},
		Entry("no audience", func(r *keeper.TokenRequest) { r.Audience = "" }, "needs an audience"),
		Entry("no subject", func(r *keeper.TokenRequest) { r.Subject = "" }, "needs an audience and a subject"),
		Entry("no lifetime", func(r *keeper.TokenRequest) { r.Lifetime = 0 }, "a token lasts from a second"),
		Entry("a day", func(r *keeper.TokenRequest) { r.Lifetime = 24 * time.Hour }, "a token lasts from a second to 1h0m0s, not 24h0m0s"),
		Entry("a claim of its own", func(r *keeper.TokenRequest) { r.Claims = map[string]any{"iss": "https://other.example.com"} }, "claim iss is not for the caller"),
	)

	It("gives no token by another key than it publishes", func() {
		other := must(ecdsa.GenerateKey(elliptic.P256(), rand.Reader))
		issuer := must(jwtissuer.New(jwtissuer.Options{Issuer: address, Signer: swapped{jwtissuer.FromKey(other), p256.Public()}}))
		_, err := issuer.Issue(ctx, request)
		Expect(err).To(MatchError(ContainSubstring("the signature is not by key")))
	})

	It("says why its key did not sign", func() {
		_, err := must(jwtissuer.New(jwtissuer.Options{Issuer: address, Signer: broken{jwtissuer.FromKey(p256)}})).Issue(ctx, request)
		Expect(err).To(MatchError(ContainSubstring("AccessDeniedException")))
	})

	DescribeTable("refuses keys that others would not take", func(key crypto.PublicKey, why string) {
		_, err := jwtissuer.New(jwtissuer.Options{Issuer: address, Signer: swapped{says: key}})
		Expect(err).To(MatchError(ContainSubstring(why)))
	},
		Entry("a short one", must(rsa.GenerateKey(rand.Reader, 1024)).Public(), "at least 2048 bits"),
		Entry("another curve", must(ecdsa.GenerateKey(elliptic.P384(), rand.Reader)).Public(), "on P-256"),
		Entry("another kind", "a password", "cannot sign tokens"),
	)

	It("does not publish keys at what is no address, such as the ID of a client", func() {
		for _, name := range []string{"client-1", "http://tokens.example.com", address + "/"} {
			_, err := must(jwtissuer.New(jwtissuer.Options{Issuer: name, Signer: jwtissuer.FromKey(p256)})).Handler()
			Expect(err).To(MatchError(ContainSubstring("an issuer is an https address")), name)
		}
	})

	It("does not show a token in a log", func() {
		token := *must(must(jwtissuer.New(jwtissuer.Options{Issuer: address, Signer: jwtissuer.FromKey(p256)})).Issue(ctx, request))
		Expect(fmt.Sprintf("%v %+v %#v %s", token, &token, token, token)).NotTo(ContainSubstring(token.Value))
	})
})
