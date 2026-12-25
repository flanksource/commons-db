package context

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/flanksource/commons-db/pkg/allowlist"
)

// Where op:// references are read from, in this order:
//
//   - the OnePasswordReader the context carries, in every build;
//   - with a service account token, what the build chose: the `op` CLI by
//     default, 1Password's own WebAssembly core embedded in the binary with
//     -tags onepassword_bundled, or that core loaded from a file with
//     -tags onepassword_sideload;
//   - without a token, the session `op` is signed in to on this machine.
//
// A build for GOARCH=wasm can neither start `op` nor run the core, so there a
// reader is the only way.

// onePasswordClient reads 1Password as a service account without `op`. Every
// reference, vault and item it is given has been validated.
type onePasswordClient interface {
	read(ctx Context, token, reference string) (string, error)
	vaults(ctx Context, token string) ([]OnePasswordVault, error)
	items(ctx Context, token, vault string) ([]OnePasswordItem, error)
	fields(ctx Context, token, vault, item string) ([]OnePasswordField, error)
	// warmUp is how much longer the first lookup may take than later ones.
	warmUp() time.Duration
}

// onePasswordTokenProperty is the context property that overrides the
// OP_SERVICE_ACCOUNT_TOKEN environment variable for 1Password lookups.
const onePasswordTokenProperty = "1password.service-account-token"

// opReadFunc resolves a 1Password secret reference to its plaintext value. It is
// a package var so tests can substitute a fake for 1Password.
var opReadFunc = opRead

// onePasswordCommandFunc runs the `op` CLI.
var onePasswordCommandFunc = runOnePasswordCommand

// onePasswordFingerprintKey makes token fingerprints process-local. The cache
// is also process-local, so fingerprints only need to remain stable for the
// lifetime of this process.
var onePasswordFingerprintKey = []byte(rand.Text())

// GetOnePasswordValueFromCache resolves a 1Password secret reference of the form
// op://<vault>/<item>/<field> to its value, with the context's OnePasswordReader
// when it has one. Otherwise a service-account token (the
// `1password.service-account-token` property, else the OP_SERVICE_ACCOUNT_TOKEN
// environment variable) selects non-interactive auth; without one the ambient
// `op` CLI session is used.
func GetOnePasswordValueFromCache(ctx Context, ref string) (string, error) {
	ttl := envCacheTTL(ctx, "envvar.1password.cache.timeout")
	if attached := ctx.onePasswordReader(); attached != nil {
		return envLookup{
			id:  fmt.Sprintf("1password/reader-%s/%s", attached.scope, ref),
			ttl: ttl,
			resolve: func(ctx Context) (string, time.Time, error) {
				value, err := attached.read(ctx, ref)
				return value, time.Time{}, err
			},
		}.get(ctx)
	}
	token := onePasswordToken(ctx)
	// Scope the cache entry by a token fingerprint (never the token itself) so a
	// value resolved by one service account can't satisfy another's lookup.
	return envLookup{
		id:      fmt.Sprintf("1password/%s/%s", tokenFingerprint(token), ref),
		ttl:     ttl,
		timeout: onePasswordTimeout(ctx),
		resolve: func(ctx Context) (string, time.Time, error) {
			value, err := opReadFunc(ctx, ref, token)
			return value, time.Time{}, err
		},
	}.get(ctx)
}

// onePasswordToken resolves the service-account token from context properties,
// falling back to the OP_SERVICE_ACCOUNT_TOKEN environment variable.
func onePasswordToken(ctx Context) string {
	if token := ctx.Properties().String(onePasswordTokenProperty, ""); token != "" {
		return token
	}
	return os.Getenv("OP_SERVICE_ACCOUNT_TOKEN")
}

// onePasswordTimeout bounds a lookup by who answers it: a person, the first use
// of a core that has yet to load, or else what any other lookup may take.
func onePasswordTimeout(ctx Context) time.Duration {
	if ctx.onePasswordReader() != nil {
		return envLookupTimeout(ctx, false)
	}
	ambient := onePasswordToken(ctx) == ""
	timeout := envLookupTimeout(ctx, ambient)
	if !ambient && onePassword != nil {
		timeout += onePassword.warmUp()
	}
	return timeout
}

// tokenFingerprint returns a short, non-reversible identifier for a token so it
// can key a cache entry without exposing the secret. The empty token (ambient
// CLI session) fingerprints to "session".
func tokenFingerprint(token string) string {
	if token == "" {
		return "session"
	}
	digest := hmac.New(sha256.New, onePasswordFingerprintKey)
	_, _ = digest.Write([]byte(token))
	return hex.EncodeToString(digest.Sum(nil)[:8])
}

// opRead reads a single reference: with a token as that service account, without
// one through the signed-in `op`.
func opRead(ctx Context, ref, token string) (string, error) {
	checked, err := validateOnePasswordReference(ref)
	if err != nil {
		return "", err
	}
	if onePassword != nil && token != "" {
		return onePassword.read(ctx, token, checked)
	}
	stdout, err := onePasswordCommandFunc(ctx, token, "read", "--no-newline", "--", checked)
	if err != nil {
		return "", err
	}
	return string(stdout), nil
}

// onePasswordRefAlphabet is every byte a reference may contain: the characters
// RFC 3986 allows in a URI, plus the space that unencoded vault and item names
// still carry in practice. validateOnePasswordReference returns a reference
// copied out of this constant, so a caller cannot hand `op` a byte — an option
// prefix, a control character, a quote — that this package did not spell out.
const onePasswordRefAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~:/?#[]@!$&'()*+,;= %"

// validateOnePasswordReference checks ref and returns the reference to actually
// use. It returns the value rather than only an error so that a caller cannot
// validate one string and then pass a different, unchecked one to the CLI.
func validateOnePasswordReference(ref string) (string, error) {
	invalid := fmt.Errorf("invalid 1password reference: expected op://<vault>/<item>/<field>")
	checked, ok := allowlist.Copy(ref, onePasswordRefAlphabet)
	if !ok {
		return "", fmt.Errorf("invalid 1password reference: only printable URI characters are allowed")
	}
	u, err := url.Parse(checked)
	if err != nil || u.Scheme != "op" || u.Host == "" || u.User != nil || u.Port() != "" || u.Fragment != "" {
		return "", invalid
	}
	parts := strings.Split(strings.TrimPrefix(u.EscapedPath(), "/"), "/")
	if len(parts) < 2 {
		return "", invalid
	}
	for _, value := range parts {
		if value == "" {
			return "", invalid
		}
	}
	return checked, nil
}
