package context

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/flanksource/commons-db/types"
)

// hostCredentialTimeout leaves a person time to answer the operating system, which
// may ask before it opens a keychain item.
func hostCredentialTimeout(ctx Context) time.Duration {
	return ctx.Properties().Duration("envvar.host-credential.lookup.timeout", 2*time.Minute)
}

// GetGitCredentialFromCache is the password that git's credential helpers have for
// what reference names, such as the osxkeychain helper on macOS. git never prompts
// for one that they do not have.
func GetGitCredentialFromCache(ctx Context, reference string) (string, error) {
	wanted, err := types.ParseGitCredentialReference(reference)
	if err != nil {
		return "", err
	}
	return envLookup{
		id:      "git-credential/" + reference,
		ttl:     envCacheTTL(ctx, "envvar.host-credential.cache.timeout"),
		timeout: hostCredentialTimeout(ctx),
		resolve: func(ctx Context) (string, time.Time, error) {
			answer, err := fillGitCredential(ctx, wanted)
			if err != nil {
				return "", time.Time{}, fmt.Errorf("%s: %w", reference, err)
			}
			password, expires, err := parseGitCredential(string(answer))
			if err != nil {
				return "", time.Time{}, fmt.Errorf("%s: %w", reference, err)
			}
			return password, expires, nil
		},
	}.get(ctx)
}

// gitCredentialRequest is wanted in the format of git-credential(1).
func gitCredentialRequest(wanted types.GitCredentialReference) string {
	request := "protocol=https\nhost=" + wanted.Host + "\n"
	if wanted.Path != "" {
		request += "path=" + wanted.Path + "\n"
	}
	if wanted.Username != "" {
		request += "username=" + wanted.Username + "\n"
	}
	return request + "\n"
}

// parseGitCredential reads the password of git's answer, and when to stop using
// it: a minute before it expires, or zero when it does not say.
func parseGitCredential(answer string) (string, time.Time, error) {
	var password string
	var expires time.Time
	for line := range strings.Lines(answer) {
		key, value, _ := strings.Cut(strings.TrimRight(line, "\r\n"), "=")
		switch key {
		case "password":
			password = value
		case "password_expiry_utc":
			seconds, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				return "", time.Time{}, errors.New("git's credential helper gave an expiry that is not a number of seconds")
			}
			expires = time.Unix(seconds, 0).Add(-time.Minute)
		}
	}
	if password == "" {
		return "", time.Time{}, errors.New("git's credential helpers have no password for it")
	}
	if !expires.IsZero() && !time.Now().Before(expires) {
		return "", time.Time{}, errors.New("the password of git's credential helper expires too soon")
	}
	return password, expires, nil
}

// readKeychainFunc is a variable so that tests need no keychain.
var readKeychainFunc = readKeychain

// GetKeychainValueFromCache is the item of the operating system's keychain that
// reference names: Keychain on macOS, Secret Service on Linux, Credential Manager
// on Windows.
func GetKeychainValueFromCache(ctx Context, reference string) (string, error) {
	wanted, err := types.ParseKeychainReference(reference)
	if err != nil {
		return "", err
	}
	return envLookup{
		id:      "keychain/" + reference,
		ttl:     envCacheTTL(ctx, "envvar.host-credential.cache.timeout"),
		timeout: hostCredentialTimeout(ctx),
		resolve: func(Context) (string, time.Time, error) {
			value, err := readKeychainFunc(wanted)
			if err != nil {
				return "", time.Time{}, fmt.Errorf("%s: %w", reference, err)
			}
			if value == "" {
				return "", time.Time{}, fmt.Errorf("%s: the keychain item is empty", reference)
			}
			return value, time.Time{}, nil
		},
	}.get(ctx)
}
