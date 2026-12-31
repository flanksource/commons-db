package types

import (
	"errors"
	"net/url"
	"strings"
	"unicode"
)

const (
	// GitCredentialScheme prefixes a reference to the password that git's
	// credential helpers have for a host:
	// git-credential://<host>[/<path>][?username=<username>].
	GitCredentialScheme = "git-credential://"
	// KeychainScheme prefixes a reference to an item of the operating system's
	// keychain: keychain://<service>/<account>, each percent-encoded.
	KeychainScheme = "keychain://"
)

// GitCredentialReference is what git's credential helpers are asked for, always
// over https.
type GitCredentialReference struct {
	Host, Path, Username string
}

// KeychainReference names an item of the operating system's keychain.
type KeychainReference struct {
	Service, Account string
}

// ParseGitCredentialReference refuses what could add a line to git's credential
// request. Its error does not repeat the reference, since somebody can put a
// secret where one should be.
func ParseGitCredentialReference(reference string) (GitCredentialReference, error) {
	invalid := errors.New("invalid git credential reference: want git-credential://<host>[/<path>][?username=<username>]")
	if !strings.HasPrefix(reference, GitCredentialScheme) {
		return GitCredentialReference{}, invalid
	}
	u, err := url.Parse(reference)
	if err != nil || u.Hostname() == "" || u.User != nil || strings.Contains(reference, "#") {
		return GitCredentialReference{}, invalid
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return GitCredentialReference{}, invalid
	}
	usernames := query["username"]
	delete(query, "username")
	if len(query) > 0 || len(usernames) > 1 {
		return GitCredentialReference{}, invalid
	}
	parsed := GitCredentialReference{Host: u.Host, Path: strings.TrimPrefix(u.Path, "/"), Username: strings.Join(usernames, "")}
	if strings.ContainsFunc(parsed.Host+parsed.Path+parsed.Username, unicode.IsControl) {
		return GitCredentialReference{}, invalid
	}
	return parsed, nil
}

// ParseKeychainReference reads a keychain reference. Its error does not repeat
// the reference either.
func ParseKeychainReference(reference string) (KeychainReference, error) {
	invalid := errors.New("invalid keychain reference: want keychain://<service>/<account>, with any / in either written as %2F")
	rest, ok := strings.CutPrefix(reference, KeychainScheme)
	rawService, rawAccount, found := strings.Cut(rest, "/")
	if !ok || !found || strings.Contains(rawAccount, "/") {
		return KeychainReference{}, invalid
	}
	service, serviceErr := url.PathUnescape(rawService)
	account, accountErr := url.PathUnescape(rawAccount)
	if serviceErr != nil || accountErr != nil || service == "" || account == "" || strings.ContainsFunc(service+account, unicode.IsControl) {
		return KeychainReference{}, invalid
	}
	return KeychainReference{Service: service, Account: account}, nil
}
