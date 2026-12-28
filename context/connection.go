package context

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"strings"

	"github.com/flanksource/commons/logger"
	"github.com/google/uuid"
	"github.com/samber/lo"
	"gorm.io/gorm"

	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/types"
)

var (
	ErrNotFound          = errors.New("NOT_FOUND")
	ErrConnectionExpired = errors.New("connection expired")
)

// extractConnectionNameType extracts the name and connection type from a connection
// string formatted as
//
//	(Deprecated) "connection://<type>/<namespace>/<name>").
//	"connection://<namespace>/<name>".
//	"connection://<name>".
func extractConnectionNameType(connectionString string) (name, namespace string, found bool) {
	prefix := "connection://"

	if !strings.HasPrefix(connectionString, prefix) {
		return
	}

	found = true

	connectionString = strings.TrimPrefix(connectionString, prefix)
	parts := strings.Split(connectionString, "/")
	parts = lo.Map(parts, func(item string, _ int) string {
		return strings.TrimSpace(item)
	})

	switch len(parts) {
	case 3:
		name, namespace = parts[2], parts[1]

	case 2:
		name, namespace = parts[1], parts[0]

	case 1:
		name = parts[0]

	default:
		found = false
	}

	// namespace can be left unspecified but name is mandatory.
	if name == "" {
		found = false
	}

	return
}

// HydrateConnectionByURL retrieves a connection from the given connection string.
// The connection string is expected to be in one of the following forms:
//   - connection://<namespace>/<name> or connection://<name>
//   - the UUID of the connection.
func HydrateConnectionByURL(ctx Context, connectionString string) (*models.Connection, error) {
	if connectionString == "" {
		return nil, nil
	}

	_, uuidErr := uuid.Parse(connectionString)
	isConnectionUUID := uuidErr == nil

	if !isConnectionUUID && !strings.HasPrefix(connectionString, "connection://") {
		// A bare name, such as mydb, also parses as a URL: the context's
		// resolver gets the first say on it.
		if resolver := ctx.connectionResolver(); resolver != nil && !strings.Contains(connectionString, "://") {
			connection, err := resolver(ctx, "connection://"+connectionString)
			if err != nil {
				return nil, fmt.Errorf("failed to find connection (%s): %w", connectionString, err)
			}
			if connection != nil {
				return HydrateConnection(ctx, connection)
			}
		}
		if _url, err := url.Parse(connectionString); err == nil {
			return models.ConnectionFromURL(*_url), nil
		}
	}

	_, _, formatOK := extractConnectionNameType(connectionString)
	if !formatOK && !isConnectionUUID {
		// Must be in one of the correct forms.
		return nil, fmt.Errorf("invalid connection string: %q. Expected connection string (connection://<namespace>/<name>), uuid or a URL", connectionString)
	}

	connection, err := FindConnectionByURL(ctx, connectionString)
	if err != nil {
		return nil, fmt.Errorf("failed to find connection (%s): %w", connectionString, err)
	}

	if connection == nil {
		return nil, fmt.Errorf("connection %q not found", connectionString)
	}

	// Hydrated connections deliberately are not cached. They contain resolved
	// credentials and, for port-forward URLs, an ephemeral localhost port. The
	// narrower env-value and forward caches provide reuse without making database
	// edits or secret rotations stale for the lifetime of a connection cache entry.
	return HydrateConnection(ctx, connection)
}

func IsValidConnectionURL(connectionString string) bool {
	if _, err := uuid.Parse(connectionString); err == nil {
		return true
	}
	_, _, found := extractConnectionNameType(connectionString)
	return found
}

// ConnectionCacheIdentity returns a credential-safe identity for metadata
// derived through this context. Stored references include their update time so
// an edit invalidates old metadata; inline URLs are hashed so credentials never
// become observable cache keys.
func (ctx Context) ConnectionCacheIdentity(connectionString string) (string, error) {
	scope := ctx.ConnectionCacheScope()
	if !IsValidConnectionURL(connectionString) {
		return fmt.Sprintf("%s:inline:%x", scope, sha256.Sum256([]byte(connectionString))), nil
	}
	connection, err := FindConnectionByURL(ctx, connectionString)
	if err != nil {
		return "", fmt.Errorf("resolve connection cache identity: %w", err)
	}
	if connection == nil {
		return "", fmt.Errorf("connection %q not found", connectionString)
	}
	identity := fmt.Sprintf("%s:connection:%s:%d", scope, connection.ID, connection.UpdatedAt.UnixNano())
	// An opentelemetry connection reads what the one it names reaches, which can
	// be edited without it.
	if connection.Type == models.ConnectionTypeOpenTelemetry && connection.Properties["connection"] != "" {
		backend, err := namedBackend(ctx, connection)
		if err != nil {
			return "", fmt.Errorf("resolve connection cache identity: %w", err)
		}
		if backend, err = resolvedAddress(ctx, *backend); err != nil {
			return "", fmt.Errorf("resolve connection cache identity: %w", err)
		}
		identity += ":" + ConnectionFingerprint(*backend)
	}
	return identity, nil
}

// resolvedAddress is connection with the references in what
// ConnectionFingerprint reads resolved, since a secret or config map can change
// without the connection. It expands no workload URL, which can open a tunnel.
func resolvedAddress(ctx Context, connection models.Connection) (*models.Connection, error) {
	cluster, err := ctx.WithConnectionKubernetes(&connection)
	if err != nil {
		return nil, err
	}
	for _, value := range []*string{&connection.URL, &connection.Username} {
		if *value, err = GetEnvStringFromCache(cluster, *value, connection.Namespace); err != nil {
			return nil, err
		}
	}
	connection.Properties = maps.Clone(connection.Properties)
	for name, value := range connection.Properties {
		if connection.Properties[name], err = propertyValue(cluster, name, value, connection.Namespace); err != nil {
			return nil, err
		}
	}
	return &connection, nil
}

// propertyValue resolves a property of a connection. NestedConnectionProperty
// keeps a reference to a connection, which it names and takes no credential from.
func propertyValue(ctx Context, name, value, namespace string) (string, error) {
	if name == NestedConnectionProperty && strings.HasPrefix(value, types.ConnectionScheme) {
		return value, nil
	}
	return GetEnvStringFromCache(ctx, value, namespace)
}

// namedBackend is the connection an opentelemetry one names, found as
// HydrateConnection and HydrateConnectionByURL find it but not hydrated. An
// inline URL is a connection with nothing but that URL.
func namedBackend(ctx Context, connection *models.Connection) (*models.Connection, error) {
	cluster, err := ctx.WithConnectionKubernetes(connection)
	if err != nil {
		return nil, err
	}
	property := connection.Properties[NestedConnectionProperty]
	reference, err := propertyValue(cluster, NestedConnectionProperty, property, connection.Namespace)
	if err != nil {
		return nil, err
	}
	reference = strings.TrimSpace(reference)
	if !IsValidConnectionURL(reference) {
		if resolver := ctx.connectionResolver(); resolver != nil && !strings.Contains(reference, "://") {
			if backend, err := resolver(ctx, "connection://"+reference); err != nil || backend != nil {
				return backend, err
			}
		}
		return &models.Connection{URL: reference}, nil
	}
	backend, err := FindConnectionByURL(ctx, reference)
	if err == nil && backend == nil {
		return nil, fmt.Errorf("connection %q not found", property)
	}
	return backend, err
}

// fingerprintKey keys the hashes of connection details, some of which can hold
// a credential, so that one cannot be guessed from its hash.
var fingerprintKey = []byte(rand.Text())

// ConnectionFingerprint identifies what a connection reaches and as whom, for
// the life of this process. It leaves the password and certificate out:
// UpdatedAt says when those changed.
func ConnectionFingerprint(connection models.Connection) string {
	encoded, err := json.Marshal([]any{connection.ID, connection.Type, connection.URL, connection.Username, connection.Properties, connection.InsecureTLS, connection.UpdatedAt})
	if err != nil {
		panic(fmt.Sprintf("encode connection fingerprint: %v", err))
	}
	digest := hmac.New(sha256.New, fingerprintKey)
	_, _ = digest.Write(encoded)
	return fmt.Sprintf("%x", digest.Sum(nil))
}

// FindConnectionByURL retrieves a connection from the given connection string.
// The connection string is expected to be in one of the following forms:
//   - connection://<namespace>/<name> or connection://<name>
//   - the UUID of the connection.
func FindConnectionByURL(ctx Context, connectionString string) (*models.Connection, error) {
	if resolver := ctx.connectionResolver(); resolver != nil {
		connection, err := resolver(ctx, connectionString)
		if err != nil {
			return nil, err
		}
		if connection != nil {
			return connection, nil
		}
		if ctx.DB() == nil {
			// The resolver is every connection this context knows: a reference it
			// does not resolve is not found, as one missing from the table is.
			return nil, nil
		}
	}
	db := ctx.DB()

	if db == nil {
		return nil, fmt.Errorf("db is not configured")
	}

	if _, err := uuid.Parse(connectionString); err == nil {
		var connection models.Connection
		if err := db.Where("id = ?", connectionString).First(&connection).Error; err != nil {
			return nil, err
		}
		return &connection, nil
	}

	name, namespace, found := extractConnectionNameType(connectionString)
	if !found {
		return nil, fmt.Errorf("invalid connection string: %q. Must be in connection://<namespace>/<name> format", connectionString)
	}

	var connection *models.Connection
	var err error
	if namespace == "" {
		connection, err = findConnectionByName(ctx, name)
	} else {
		connection, err = FindConnection(ctx, name, namespace)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to find connection (name=%s, namespace=%s): %w", name, namespace, err)
	}

	return connection, nil
}

// findConnectionByName resolves an unqualified connection://<name> reference.
// Connection names are unique in the persisted schema, so an omitted namespace
// means lookup by that stable name rather than inheriting the caller's namespace.
func findConnectionByName(ctx Context, name string) (*models.Connection, error) {
	var connection models.Connection
	db := ctx.DB()
	if db == nil {
		return nil, fmt.Errorf("db is not configured")
	}
	if err := db.Where("name = ?", name).First(&connection).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &connection, nil
}

// FindConnection returns the connection with the given type and name
func FindConnection(ctx Context, name, namespace string) (*models.Connection, error) {
	if resolver := ctx.connectionResolver(); resolver != nil {
		reference := "connection://" + name
		if namespace != "" {
			reference = "connection://" + namespace + "/" + name
		}
		resolved, err := resolver(ctx, reference)
		if err != nil || resolved != nil {
			return resolved, err
		}
	}
	var connection models.Connection

	if namespace == "" {
		namespace = ctx.GetNamespace()
	}

	db := ctx.DB()

	if db == nil {
		return nil, fmt.Errorf("db is not configured")
	}

	lookup := db.Where("name = ?", name)
	if namespace != "" {
		lookup = lookup.Where("namespace = ?", namespace)
	}
	if err := lookup.First(&connection).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}

	if connection.ID == uuid.Nil {
		// NOTE: For backward compatibility reason we use the namespace as the connection type
		// Before: connection://<type>/<name>
		// Now: connection://<namespace>/<name.
		if err := ctx.DB().Where("name = ? AND type = ?", name, namespace).
			First(&connection).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		} else if connection.ID != uuid.Nil {
			logger.Warnf("connection format connection://<type>/<name> has been deprecated. Use connection://<namespace>/<name> or connection://<name>")
		} else if errors.Is(err, gorm.ErrRecordNotFound) || connection.ID == uuid.Nil {
			// The connection does not exist either way
			return nil, nil
		}
	}

	return &connection, nil
}

func (ctx Context) GetConnection(name, namespace string) (*models.Connection, error) {
	return GetConnection(ctx, name, namespace)
}

func GetConnection(ctx Context, name, namespace string) (*models.Connection, error) {
	connection, err := FindConnection(ctx, name, namespace)
	if err != nil {
		return nil, err
	}

	if connection == nil {
		return nil, ErrNotFound
	}

	return HydrateConnection(ctx, connection)
}

// hydrateConnectionSecrets resolves each named secret into a new map, so a
// connection shared with a cache keeps its references.
func hydrateConnectionSecrets(ctx Context, connection *models.Connection) (types.EnvVarMap, error) {
	if connection.Secrets == nil {
		return nil, nil
	}
	hydrated := make(types.EnvVarMap, len(connection.Secrets))
	for name, secret := range connection.Secrets {
		if secret.IsEmpty() {
			return nil, fmt.Errorf("connection %q secret %q has no value or valueFrom", connection.Name, name)
		}
		value, err := GetEnvValueFromCache(ctx, secret, connection.Namespace)
		if err != nil {
			return nil, fmt.Errorf("connection %q secret %q: %w", connection.Name, name, err)
		}
		hydrated[name] = types.EnvVar{ValueStatic: value}
	}
	return hydrated, nil
}

// HydrateConnection resolves connection's references and templates in place.
// A connection whose kubecontext property is set reads its secret://,
// configmap://, helm:// and service URL references through that kubeconfig
// context's cluster rather than the context's local client.
func HydrateConnection(ctx Context, connection *models.Connection) (*models.Connection, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var err error

	// A connection that failed to load is listed with its warnings, but using it fails.
	if len(connection.Warnings) > 0 {
		return nil, fmt.Errorf("connection %q cannot be used: %s", connection.Name, strings.Join(connection.Warnings, "; "))
	}

	ctx, err = ctx.WithConnectionKubernetes(connection)
	if err != nil {
		return nil, err
	}

	if connection.URL, err = GetEnvStringFromCache(ctx, connection.URL, connection.Namespace); err != nil {
		return nil, err
	}

	if connection.Username, err = GetEnvStringFromCache(ctx, connection.Username, connection.Namespace); err != nil {
		return nil, err
	}

	if connection.Password, err = GetEnvStringFromCache(ctx, connection.Password, connection.Namespace); err != nil {
		return nil, err
	}

	if connection.Certificate, err = GetEnvStringFromCache(ctx, connection.Certificate, connection.Namespace); err != nil {
		return nil, err
	}

	for k, v := range connection.Properties {
		if v, err = propertyValue(ctx, k, v, connection.Namespace); err != nil {
			return nil, err
		} else {
			connection.Properties[k] = v
		}
	}

	if connection.Secrets, err = hydrateConnectionSecrets(ctx, connection); err != nil {
		return nil, err
	}

	// Remove newlines and spaces around username,password & url
	connection.URL = strings.TrimSpace(connection.URL)
	connection.Username = strings.TrimSpace(connection.Username)
	connection.Password = strings.TrimSpace(connection.Password)

	// Expand a workload URL (svc://, ip://, proxy://, host://) picked in the
	// connection form into a concrete address using the cluster client.
	if connection.URL, err = ctx.expandServiceURL(connection.URL, connection.Type, connection.Namespace); err != nil {
		return nil, err
	}

	domain := ""
	parts := strings.Split(connection.Username, "@")
	if len(parts) == 2 {
		domain = parts[1]
	}

	if err := templateConnection(connection, map[string]any{
		"name":       connection.Name,
		"type":       connection.Type,
		"namespace":  connection.Namespace,
		"username":   url.QueryEscape(connection.Username),
		"password":   url.QueryEscape(connection.Password),
		"domain":     domain,
		"properties": connection.Properties,
	}); err != nil {
		return nil, err
	}
	if err := hydrateHeaders(ctx, connection); err != nil {
		return nil, err
	}
	return connection, nil
}
