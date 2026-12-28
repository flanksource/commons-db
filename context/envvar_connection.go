package context

import (
	gocontext "context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/types"
)

// NestedConnectionProperty names another connection as a whole, as an
// opentelemetry connection does, so that a reference in it is not a credential.
const NestedConnectionProperty = "connection"

// connectionTimeout leaves room for a plugin's own minute, and for the prompt of
// a 1Password reference in a connection.
func connectionTimeout(ctx Context) time.Duration {
	return ctx.Properties().Duration("envvar.connection.lookup.timeout", 2*time.Minute)
}

// GetConnectionCredentialFromCache is the password or token of the connection
// that reference names. It is kept until a minute before the connection expires,
// or else for envvar.connection.cache.timeout, and never longer than what the
// connection made it from. A plugin's refusal keeps its reason: plugin.ReasonOf.
func GetConnectionCredentialFromCache(ctx Context, reference string) (string, error) {
	if err := types.ValidateConnectionReference(reference); err != nil {
		return "", err
	}
	ctx, cancel := ctx.outsideConnection()
	defer cancel()
	value, err := envLookup{
		id:         connectionCredentialCacheID(ctx, reference),
		connection: reference,
		ttl:        envCacheTTL(ctx, "envvar.connection.cache.timeout"),
		timeout:    connectionTimeout(ctx),
		resolve:    func(ctx Context) (string, time.Time, error) { return connectionCredential(ctx, reference) },
	}.get(ctx)
	if err != nil {
		return "", fmt.Errorf("the credential of %s: %w", reference, err)
	}
	return value, nil
}

// InvalidateConnectionCredential makes the next lookup of the credential of a
// connection ask for it again, along with what it was made from. It is for when
// a server refuses the credential.
func InvalidateConnectionCredential(ctx Context, reference string) error {
	if err := types.ValidateConnectionReference(reference); err != nil {
		return err
	}
	ctx, cancel := ctx.outsideConnection()
	defer cancel()
	dropEnvValue(ctx, connectionCredentialCacheID(ctx, reference))
	return nil
}

// connectionCredentialCacheID is scoped to what answers the reference, and to
// the cluster that a stored connection's own references are read from. A context
// can have no cluster: then it is an error only for a value that is in one.
func connectionCredentialCacheID(ctx Context, reference string) string {
	_, cluster, err := localKubernetesCacheScope(ctx)
	if err != nil {
		cluster = "no-cluster"
	}
	return fmt.Sprintf("connection/%s/%s/%s", ctx.ConnectionCacheScope(), cluster, reference)
}

type outsideConnectionKey struct{}

// insideConnection is k, in the cluster that a connection selects, which
// remembers the context that the connection was found with.
func (k Context) insideConnection(cluster Context) Context {
	return cluster.WithValue(outsideConnectionKey{}, k)
}

// outsideConnection is the context to find another connection with: that one is
// not read from the cluster that this connection selects.
func (k Context) outsideConnection() (Context, gocontext.CancelFunc) {
	outside, ok := k.Value(outsideConnectionKey{}).(Context)
	if !ok {
		return k, func() {}
	}
	if deadline, ok := k.Deadline(); ok {
		return outside.WithDeadline(deadline)
	}
	return outside, func() {}
}

// connectionCredential is the credential of a connection, and when to stop using
// it: a minute before it expires, or zero when it does not.
func connectionCredential(ctx Context, reference string) (string, time.Time, error) {
	connection, err := FindConnectionByURL(ctx, reference)
	if err != nil {
		return "", time.Time{}, err
	}
	if connection == nil {
		return "", time.Time{}, errors.New("there is no such connection")
	}
	read, err := credentialField(connection)
	if err != nil {
		return "", time.Time{}, err
	}
	// What a credential does not depend on is not looked up. An address can open
	// a tunnel.
	needed := *connection
	needed.URL, needed.Certificate, needed.Secrets = "", "", nil
	needed.Properties = maps.Clone(connection.Properties)
	delete(needed.Properties, HeadersProperty)
	hydrated, err := HydrateConnection(ctx, &needed)
	if err != nil {
		return "", time.Time{}, err
	}
	value := strings.TrimSpace(read(hydrated))
	if value == "" {
		return "", time.Time{}, errors.New("its password or token is empty")
	}
	if connection.ExpiresAt == nil || connection.ExpiresAt.IsZero() {
		return value, time.Time{}, nil
	}
	expires := connection.ExpiresAt.Add(-time.Minute)
	if !time.Now().Before(expires) {
		return "", time.Time{}, errors.New("it expires too soon")
	}
	return value, expires, nil
}

// credentialField reads the one value that is the credential of a connection: its
// password, or the bearer token of an HTTP one.
func credentialField(connection *models.Connection) (func(*models.Connection) string, error) {
	password := func(c *models.Connection) string { return c.Password }
	token := func(*models.Connection) string { return "" }
	switch {
	case connection.Properties["sessionToken"] != "", isAWSConnection(connection.Type):
		return nil, fmt.Errorf("a connection of type %s has an access key and a secret key, which are not one value", connection.Type)
	case isHTTPConnection(connection.Type):
		authType := strings.ToLower(strings.TrimSpace(connection.Properties["authType"]))
		if authType != "" && authType != "basic" {
			return nil, fmt.Errorf("it has no password or token: its authType is %s", authType)
		}
		if connection.Properties["password"] != "" {
			password = func(c *models.Connection) string { return c.Properties["password"] }
		}
		if authType == "" {
			token = func(c *models.Connection) string { return c.Properties["bearer"] }
		}
	}
	switch hasPassword, hasToken := password(connection) != "", token(connection) != ""; {
	case hasPassword && hasToken:
		return nil, errors.New("it has both a password and a bearer token, which are not one value")
	case hasPassword:
		return password, nil
	case hasToken:
		return token, nil
	}
	return nil, fmt.Errorf("a connection of type %s without a password or a token has no credential that is one value", connection.Type)
}

func isAWSConnection(connectionType string) bool {
	switch connectionType {
	case models.ConnectionTypeAWS, models.ConnectionTypeAWSKMS, models.ConnectionTypeS3:
		return true
	}
	return false
}

// isHTTPConnection is whether connection.HTTPConnection is made from the type.
func isHTTPConnection(connectionType string) bool {
	switch connectionType {
	case models.ConnectionTypeHTTP, models.ConnectionTypePrometheus, models.ConnectionTypeOpenSearch,
		models.ConnectionTypeElasticSearch, models.ConnectionTypeLoki, models.ConnectionTypeJaeger:
		return true
	}
	return false
}
