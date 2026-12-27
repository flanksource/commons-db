// Package jwtissuer signs JWTs with a key that it never sees, such as one in a KMS
// or a Secure Enclave, and publishes the public half as an OpenID Connect issuer.
//
// It decides nothing: whoever calls Issue has to know that the subject may have the
// token.
package jwtissuer

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/asn1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/flanksource/commons-db/secret/keeper"
)

const (
	// ConfigurationPath and KeysPath are where whoever trusts an issuer finds its
	// keys, below its address.
	ConfigurationPath = "/.well-known/openid-configuration"
	KeysPath          = "/.well-known/jwks.json"

	// MaxLifetime is the longest that a token can last.
	MaxLifetime = time.Hour

	minBits = 2048
)

// Signer has a key, and signs with it.
type Signer interface {
	// Public is an *rsa.PublicKey or a P-256 *ecdsa.PublicKey.
	Public() crypto.PublicKey
	// Sign signs a SHA-256 digest: by PKCS #1 v1.5 with RSA, and in ASN.1 with ECDSA.
	Sign(ctx context.Context, digest []byte) ([]byte, error)
}

type local struct{ crypto.Signer }

func (l local) Sign(_ context.Context, digest []byte) ([]byte, error) {
	return l.Signer.Sign(rand.Reader, digest, crypto.SHA256)
}

// FromKey signs with a key of this process or of its hardware.
func FromKey(key crypto.Signer) Signer { return local{key} }

// Options are what an issuer is made of.
type Options struct {
	// Issuer is the iss of its tokens. For others to find its keys it is an https
	// address, and for private_key_jwt the ID of a client.
	Issuer string
	Signer Signer
	// Others are public keys to publish beside that of Signer. To change keys, publish
	// the new one here first, and the old one until its last token is over.
	Others []crypto.PublicKey
	// Now is time.Now, but for tests.
	Now func() time.Time
}

// Issuer signs tokens.
type Issuer struct {
	options Options
	method  jwt.SigningMethod
	keys    []Key
}

var _ keeper.TokenIssuer = (*Issuer)(nil)

// Key is a public key as a JWK.
type Key struct {
	Type      string `json:"kty"`
	ID        string `json:"kid"`
	Use       string `json:"use"`
	Algorithm string `json:"alg"`
	N         string `json:"n,omitempty"`
	E         string `json:"e,omitempty"`
	Curve     string `json:"crv,omitempty"`
	X         string `json:"x,omitempty"`
	Y         string `json:"y,omitempty"`
}

// New checks the keys of an issuer.
func New(options Options) (*Issuer, error) {
	if options.Issuer == "" || options.Signer == nil {
		return nil, errors.New("jwt issuer: an issuer and a signer are required")
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	i := &Issuer{options: options}
	for n, public := range append([]crypto.PublicKey{options.Signer.Public()}, options.Others...) {
		key, err := publish(public)
		if err != nil {
			return nil, fmt.Errorf("jwt issuer: key %d: %w", n+1, err)
		}
		if slices.ContainsFunc(i.keys, func(other Key) bool { return other.ID == key.ID }) {
			return nil, fmt.Errorf("jwt issuer: key %d is there twice", n+1)
		}
		i.keys = append(i.keys, key)
	}
	i.method = jwt.GetSigningMethod(i.keys[0].Algorithm)
	return i, nil
}

func publish(public crypto.PublicKey) (Key, error) {
	encode := base64.RawURLEncoding.EncodeToString
	var key Key
	var thumbprint string // RFC 7638, so that a key always has the same ID.
	switch public := public.(type) {
	case *rsa.PublicKey:
		if public == nil || public.N == nil || public.N.BitLen() < minBits {
			return key, fmt.Errorf("an RSA key has at least %d bits", minBits)
		}
		key = Key{Type: "RSA", Algorithm: "RS256", N: encode(public.N.Bytes()), E: encode(big.NewInt(int64(public.E)).Bytes())}
		thumbprint = `{"e":"` + key.E + `","kty":"RSA","n":"` + key.N + `"}`
	case *ecdsa.PublicKey:
		if public == nil || public.Curve != elliptic.P256() {
			return key, errors.New("an ECDSA key is on P-256")
		}
		point, err := public.Bytes()
		if err != nil {
			return key, err
		}
		key = Key{Type: "EC", Algorithm: "ES256", Curve: "P-256", X: encode(point[1:33]), Y: encode(point[33:])}
		thumbprint = `{"crv":"P-256","kty":"EC","x":"` + key.X + `","y":"` + key.Y + `"}`
	default:
		return key, fmt.Errorf("a %T cannot sign tokens: want RSA or ECDSA on P-256", public)
	}
	sum := sha256.Sum256([]byte(thumbprint))
	key.ID, key.Use = encode(sum[:]), "sig"
	return key, nil
}

var reserved = []string{"iss", "sub", "aud", "iat", "nbf", "exp", "jti"}

// Issue signs a token.
func (i *Issuer) Issue(ctx context.Context, request keeper.TokenRequest) (*keeper.Token, error) {
	switch {
	case request.Audience == "" || request.Subject == "":
		return nil, errors.New("jwt issuer: a token needs an audience and a subject")
	case request.Lifetime < time.Second || request.Lifetime > MaxLifetime:
		return nil, fmt.Errorf("jwt issuer: a token lasts from a second to %s, not %s", MaxLifetime, request.Lifetime)
	}
	for _, name := range reserved {
		if _, there := request.Claims[name]; there {
			return nil, fmt.Errorf("jwt issuer: claim %s is not for the caller to add", name)
		}
	}
	now := i.options.Now().Truncate(time.Second)
	expires := now.Add(request.Lifetime).Truncate(time.Second)
	claims := jwt.MapClaims{}
	maps.Copy(claims, request.Claims)
	maps.Copy(claims, jwt.MapClaims{"iss": i.options.Issuer, "sub": request.Subject, "aud": request.Audience, "iat": now.Unix(), "nbf": now.Unix(), "exp": expires.Unix(), "jti": rand.Text()})
	token := jwt.NewWithClaims(i.method, claims)
	token.Header["kid"] = i.keys[0].ID
	text, err := token.SigningString()
	if err != nil {
		return nil, fmt.Errorf("jwt issuer: %w", err)
	}
	digest := sha256.Sum256([]byte(text))
	signature, err := i.options.Signer.Sign(ctx, digest[:])
	if err != nil {
		return nil, fmt.Errorf("jwt issuer: sign: %w", err)
	}
	if i.keys[0].Type == "EC" {
		if signature, err = raw(signature); err != nil {
			return nil, fmt.Errorf("jwt issuer: %w", err)
		}
	}
	// The alias of a key can come to name another, whose tokens nobody could check.
	if err := i.method.Verify(text, signature, i.options.Signer.Public()); err != nil {
		return nil, fmt.Errorf("jwt issuer: the signature is not by key %s: %w", i.keys[0].ID, err)
	}
	return &keeper.Token{Value: text + "." + base64.RawURLEncoding.EncodeToString(signature), ExpiresAt: expires}, nil
}

// raw is an ASN.1 signature as a JWT has it: r and s, of 32 bytes each.
func raw(signature []byte) ([]byte, error) {
	var parts struct{ R, S *big.Int }
	rest, err := asn1.Unmarshal(signature, &parts)
	if err != nil || len(rest) > 0 || parts.R.Sign() <= 0 || parts.S.Sign() <= 0 || parts.R.BitLen() > 256 || parts.S.BitLen() > 256 {
		return nil, errors.New("the signer gave no ECDSA signature on P-256")
	}
	out := make([]byte, 64)
	parts.R.FillBytes(out[:32])
	parts.S.FillBytes(out[32:])
	return out, nil
}

// Keys are the public keys, that of the signer first.
func (i *Issuer) Keys() []Key { return slices.Clone(i.keys) }

// Handler serves the documents that others check tokens with, at the paths below
// the issuer's address.
func (i *Issuer) Handler() (http.Handler, error) {
	address, err := url.Parse(i.options.Issuer)
	if err != nil || address.Scheme != "https" || address.Host == "" || address.User != nil || address.RawQuery != "" || address.Fragment != "" || strings.HasSuffix(address.Path, "/") {
		return nil, fmt.Errorf("jwt issuer: to publish its keys, an issuer is an https address with no slash at its end, not %q", i.options.Issuer)
	}
	var algorithms []string
	for _, key := range i.keys {
		algorithms = append(algorithms, key.Algorithm)
	}
	slices.Sort(algorithms)
	mux := http.NewServeMux()
	for path, content := range map[string]any{
		KeysPath: map[string]any{"keys": i.keys},
		ConfigurationPath: map[string]any{
			"issuer": i.options.Issuer, "jwks_uri": i.options.Issuer + KeysPath, "response_types_supported": []string{"id_token"},
			"subject_types_supported": []string{"public"}, "id_token_signing_alg_values_supported": slices.Compact(algorithms),
		},
	} {
		document, err := json.Marshal(content)
		if err != nil {
			return nil, err
		}
		mux.HandleFunc("GET "+address.Path+path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "public, max-age=300")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			_, _ = w.Write(document)
		})
	}
	return mux, nil
}
