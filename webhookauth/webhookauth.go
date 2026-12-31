// Package webhookauth verifies who sent a webhook: HTTP basic credentials, a
// GitHub signature, a Svix (standard webhooks) signature or a JWT. Auth has the
// shape of a Mission Control playbook's on.webhook.authentication.
package webhookauth

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/flanksource/commons/duration"

	"github.com/flanksource/commons-db/types"
)

// DefaultMaxBytes is GitHub's own limit on a webhook's body.
const DefaultMaxBytes = 25 << 20

// ErrUnauthorized is a request whose sender did not prove who it is.
var ErrUnauthorized = errors.New("webhook sender is not authorized")

// Auth is how senders authenticate: exactly one method.
type Auth struct {
	Basic  *Basic  `json:"basic,omitempty" yaml:"basic,omitempty"`
	Github *Github `json:"github,omitempty" yaml:"github,omitempty"`
	SVIX   *SVIX   `json:"svix,omitempty" yaml:"svix,omitempty"`
	JWT    *JWT    `json:"jwt,omitempty" yaml:"jwt,omitempty"`
}

type Basic struct {
	Username types.EnvVar `json:"username" yaml:"username"`
	Password types.EnvVar `json:"password" yaml:"password"`
}

type Github struct {
	// Token is the webhook's secret.
	Token types.EnvVar `json:"token" yaml:"token"`
}

type SVIX struct {
	// Secret is the signing secret, whsec_<base64>.
	Secret types.EnvVar `json:"secret" yaml:"secret"`
	// TimestampTolerance is how far a message's time may be from now; "" accepts
	// any, so that a captured message can be sent again.
	TimestampTolerance string `json:"verifyTimestamp,omitempty" yaml:"verifyTimestamp,omitempty"`
}

type JWT struct {
	// JWKSURI publishes the keys that sign the bearer tokens.
	JWKSURI string `json:"jwksUri" yaml:"jwksUri"`
	// Issuer and Audience are the iss a token must have and one of its aud. The
	// same keys may sign tokens meant for others, so both are required, which a
	// Mission Control playbook does not do.
	Issuer   string `json:"issuer" yaml:"issuer"`
	Audience string `json:"audience" yaml:"audience"`
}

type Options struct {
	// Resolve reads a secret, on every request, so that a rotated one is seen.
	// Required.
	Resolve func(types.EnvVar) (string, error)
	// MaxBytes bounds a request's body; 0 is DefaultMaxBytes.
	MaxBytes int64
}

// Verifier checks requests against one Auth, and is safe for concurrent use.
type Verifier struct {
	options Options
	check   func(r *http.Request, body []byte) error
}

// New is the verifier for auth, or what is wrong with it.
func New(auth Auth, options Options) (*Verifier, error) {
	if options.Resolve == nil {
		return nil, errors.New("webhook authentication: Resolve is required")
	}
	if options.MaxBytes == 0 {
		options.MaxBytes = DefaultMaxBytes
	}
	v := &Verifier{options: options}
	methods := 0
	if auth.Basic != nil {
		methods++
		v.check = func(r *http.Request, _ []byte) error { return v.basic(*auth.Basic, r) }
	}
	if auth.Github != nil {
		methods++
		v.check = func(r *http.Request, body []byte) error { return v.github(*auth.Github, r, body) }
	}
	if auth.SVIX != nil {
		methods++
		var tolerance time.Duration
		if auth.SVIX.TimestampTolerance != "" {
			parsed, err := duration.ParseDuration(auth.SVIX.TimestampTolerance)
			if err != nil || parsed <= 0 {
				return nil, fmt.Errorf("webhook authentication: svix.verifyTimestamp %q is not a positive duration", auth.SVIX.TimestampTolerance)
			}
			tolerance = time.Duration(parsed)
		}
		v.check = func(r *http.Request, body []byte) error { return v.svix(auth.SVIX.Secret, tolerance, r, body) }
	}
	if auth.JWT != nil {
		methods++
		address, err := url.Parse(auth.JWT.JWKSURI)
		if err != nil || address.Host == "" || (address.Scheme != "https" && address.Scheme != "http") {
			return nil, fmt.Errorf("webhook authentication: jwt.jwksUri %q is not an http(s) URL", auth.JWT.JWKSURI)
		}
		if auth.JWT.Issuer == "" {
			return nil, errors.New("webhook authentication: jwt.issuer is required: the iss of the tokens to accept")
		}
		if auth.JWT.Audience == "" {
			return nil, errors.New("webhook authentication: jwt.audience is required: the aud of the tokens to accept")
		}
		keys := &keySet{url: auth.JWT.JWKSURI}
		v.check = func(r *http.Request, _ []byte) error { return keys.verify(r, *auth.JWT) }
	}
	if methods != 1 {
		return nil, fmt.Errorf("webhook authentication: set exactly one of basic, github, svix and jwt, not %d", methods)
	}
	return v, nil
}

// Verify is the body of a request whose sender proved who it is. StatusOf is
// the HTTP status its error is answered with.
func (v *Verifier) Verify(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, v.options.MaxBytes))
	if err != nil {
		return nil, fmt.Errorf("read the webhook's body: %w", err)
	}
	if err := v.check(r, body); err != nil {
		return nil, err
	}
	return body, nil
}

// StatusOf is the HTTP status that answers an error of Verify.
func StatusOf(err error) int {
	switch {
	case errors.Is(err, ErrUnauthorized):
		return http.StatusUnauthorized
	case errors.As(err, new(*http.MaxBytesError)):
		return http.StatusRequestEntityTooLarge
	}
	return http.StatusInternalServerError
}

func unauthorized(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrUnauthorized, fmt.Sprintf(format, args...))
}

func (v *Verifier) secret(name string, value types.EnvVar) (string, error) {
	resolved, err := v.options.Resolve(value)
	if err != nil {
		return "", fmt.Errorf("webhook authentication: read %s: %w", name, err)
	}
	if resolved == "" {
		return "", fmt.Errorf("webhook authentication: %s is empty", name)
	}
	return resolved, nil
}

func (v *Verifier) basic(auth Basic, r *http.Request) error {
	expectedUser, err := v.secret("basic.username", auth.Username)
	if err != nil {
		return err
	}
	expectedPassword, err := v.secret("basic.password", auth.Password)
	if err != nil {
		return err
	}
	user, password, ok := r.BasicAuth()
	if !ok {
		return unauthorized("it sent no username and password")
	}
	if subtle.ConstantTimeCompare([]byte(user), []byte(expectedUser))&subtle.ConstantTimeCompare([]byte(password), []byte(expectedPassword)) == 0 {
		return unauthorized("its username or password is wrong")
	}
	return nil
}

func (v *Verifier) github(auth Github, r *http.Request, body []byte) error {
	token, err := v.secret("github.token", auth.Token)
	if err != nil {
		return err
	}
	given, ok := strings.CutPrefix(r.Header.Get("X-Hub-Signature-256"), "sha256=")
	signature, err := hex.DecodeString(given)
	if !ok || err != nil || !hmac.Equal(signature, sign([]byte(token), body)) {
		return unauthorized("its X-Hub-Signature-256 does not match")
	}
	return nil
}

func (v *Verifier) svix(secret types.EnvVar, tolerance time.Duration, r *http.Request, body []byte) error {
	encoded, err := v.secret("svix.secret", secret)
	if err != nil {
		return err
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(encoded, "whsec_"))
	if err != nil || len(key) == 0 {
		return errors.New("webhook authentication: svix.secret is not whsec_<base64>")
	}
	id, sent, signatures := svixHeaders(r.Header)
	if id == "" || sent == "" || signatures == "" {
		return unauthorized("it has no svix-id, svix-timestamp and svix-signature headers")
	}
	seconds, err := strconv.ParseInt(sent, 10, 64)
	if err != nil {
		return unauthorized("its timestamp is not a number of seconds")
	}
	if away := time.Since(time.Unix(seconds, 0)).Abs(); tolerance > 0 && away > tolerance {
		return unauthorized("its timestamp is %s from now, more than %s", away.Round(time.Second), tolerance)
	}
	expected := sign(key, fmt.Appendf(nil, "%s.%d.%s", id, seconds, body))
	for _, versioned := range strings.Fields(signatures) {
		version, given, _ := strings.Cut(versioned, ",")
		signature, err := base64.StdEncoding.DecodeString(given)
		if version == "v1" && err == nil && hmac.Equal(signature, expected) {
			return nil
		}
	}
	return unauthorized("no signature of it matches")
}

// svixHeaders reads a message's id, time and signatures from the svix-* headers,
// or from the webhook-* ones of the standard webhooks specification.
func svixHeaders(header http.Header) (id, sent, signatures string) {
	for _, prefix := range []string{"svix", "webhook"} {
		id, sent, signatures = header.Get(prefix+"-id"), header.Get(prefix+"-timestamp"), header.Get(prefix+"-signature")
		if id != "" && sent != "" && signatures != "" {
			break
		}
	}
	return id, sent, signatures
}

func sign(key, message []byte) []byte {
	h := hmac.New(sha256.New, key)
	h.Write(message)
	return h.Sum(nil)
}
