package keeper

import (
	"context"
	"time"
)

// TokenIssuer gives short-lived tokens that say who somebody is, without giving
// away what makes them: a key in a KMS or a Secure Enclave, or an account at
// another issuer. Package jwtissuer signs them with a key, and package oidcissuer
// gets them from an OpenID Connect provider.
type TokenIssuer interface {
	// Issue refuses what it cannot put in a token, and never leaves it out.
	Issue(ctx context.Context, request TokenRequest) (*Token, error)
}

// TokenRequest is what a token has to say.
type TokenRequest struct {
	// Audience is who the token is for. It is required.
	Audience string
	// Subject is who it is about. An issuer that decides this itself refuses one.
	Subject string
	// Lifetime is the longest that the token may last. An issuer that signs needs
	// it, and one that gets tokens from elsewhere takes zero for any.
	Lifetime time.Duration
	// Claims are more of them. They cannot be any of the above, nor iss, iat, nbf,
	// exp and jti.
	Claims map[string]any
}

// Token is a credential. Its Value must not be logged.
type Token struct {
	Value     string
	ExpiresAt time.Time
}

// String leaves out the token itself.
func (t Token) String() string { return "token until " + t.ExpiresAt.UTC().Format(time.RFC3339) }

// GoString is String, for %#v.
func (t Token) GoString() string { return t.String() }
