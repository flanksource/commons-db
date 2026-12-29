package profiles

import (
	stdcontext "context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/flanksource/clicky/entity"
	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/datasources"
	"github.com/flanksource/commons-db/query/schema"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// ConnectionParam is the reserved query-string key that points one run at a
// different connection than the stored profile names. It is a transport concern
// like paging, so it never reaches the profile as a template param.
const ConnectionParam = "__connection"

// ConnectionOverrideError is a connection the caller chose that cannot serve the
// run. It carries the HTTP status and the machine code the response reports.
type ConnectionOverrideError struct {
	Status int
	Code   string
	Err    error
}

func (e *ConnectionOverrideError) Error() string { return e.Err.Error() }
func (e *ConnectionOverrideError) Unwrap() error { return e.Err }

func rejectOverride(status int, code, format string, args ...any) *ConnectionOverrideError {
	return &ConnectionOverrideError{Status: status, Code: code, Err: fmt.Errorf(format, args...)}
}

type connectionOverrideKey struct{}

// withLookupConnection carries a filter lookup's ConnectionParam to the filter
// source. clicky answers a lookup from the parameters an operation declares, and
// this one is reserved rather than declared, so it would be lost on the way and
// the dropdown filled from the stored connection.
func withLookupConnection(r *http.Request) *http.Request {
	if !r.URL.Query().Has(ConnectionParam) {
		return r
	}
	return r.WithContext(stdcontext.WithValue(r.Context(), connectionOverrideKey{}, r.URL.Query().Get(ConnectionParam)))
}

// lookupConnection retargets p at the connection the lookup's request chose, or
// returns it unchanged when the request chose none.
func lookupConnection(ctx dbcontext.Context, p query.Profile) (query.Profile, error) {
	reference, chosen := ctx.Value(connectionOverrideKey{}).(string)
	if !chosen {
		return p, nil
	}
	overridden, err := OverrideConnection(ctx, p, reference)
	var rejected *ConnectionOverrideError
	if errors.As(err, &rejected) {
		return p, entity.NewStatusError(rejected.Status, rejected.Code, rejected.Error())
	}
	return overridden, err
}

// isConnectionReference reports whether s names a stored connection — a
// connection://<name> or connection://<namespace>/<name> reference, or an id —
// as opposed to an inline DSN, which is not one and may carry credentials.
func isConnectionReference(s string) bool {
	if _, err := uuid.Parse(s); err == nil {
		return true
	}
	return strings.HasPrefix(s, "connection://")
}

// findStoredConnection resolves a reference the way a provider does when it runs
// (bare name, namespace/name or id), or returns nil when no connection matches.
func findStoredConnection(ctx dbcontext.Context, reference string) (*models.Connection, error) {
	connection, err := dbcontext.FindConnectionByURL(ctx, reference)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return connection, err
}

// resolveRequiredConnection carries the default into execution when the
// provider needs a connection during preflight.
func resolveRequiredConnection(ctx dbcontext.Context, p query.Profile) (query.Profile, error) {
	if !requiresCallerConnection(p) {
		return p, nil
	}
	reference, err := ctx.DefaultConnection(p.Provider.Type)
	if err != nil {
		return p, fmt.Errorf("default %s connection: %w", p.Provider.Type, err)
	}
	p.Provider.Connection = reference
	return p, nil
}

func requiresCallerConnection(p query.Profile) bool {
	return p.Provider.Type == "opentelemetry" && p.Provider.Connection == ""
}

// OverrideConnection returns the profile retargeted at reference for one run.
// The stored profile is never written. The connection must exist and be of a
// type the profile's provider can use, as the profile form's connection picker
// already scopes it; anything else is refused, not quietly run against the
// stored connection.
func OverrideConnection(ctx dbcontext.Context, p query.Profile, reference string) (query.Profile, error) {
	reference = strings.TrimSpace(reference)
	if reference == "" {
		return p, rejectOverride(http.StatusBadRequest, "invalid_connection", "%s must not be blank", ConnectionParam)
	}
	if !isConnectionReference(reference) {
		return p, rejectOverride(http.StatusBadRequest, "invalid_connection",
			"%s %q must be a connection://<namespace>/<name> reference or a connection id", ConnectionParam, reference)
	}
	types, ok := schema.ProviderConnectionTypes(p.Provider.Type)
	if !ok {
		var err error
		if types, ok, err = datasources.ConnectionTypes(ctx, p.Provider.Type); err != nil {
			return p, rejectOverride(http.StatusBadGateway, "data_source_failed", "data source %q: %w", p.Provider.Type, err)
		}
	}
	if _, unknown := query.GetProvider(p.Provider.Type); !ok && unknown != nil {
		return p, rejectOverride(http.StatusBadRequest, "connection_override_unsupported",
			"provider %q does not take a connection override: there is no provider of that name, nor a datasource-%s plugin", p.Provider.Type, p.Provider.Type)
	}
	if !ok || len(types) == 0 {
		return p, rejectOverride(http.StatusBadRequest, "connection_override_unsupported",
			"provider %q does not take a connection override", p.Provider.Type)
	}
	connection, err := findStoredConnection(ctx, reference)
	if err != nil {
		return p, rejectOverride(http.StatusInternalServerError, "connection_lookup_failed", "look up connection %q: %w", reference, err)
	}
	if connection == nil {
		return p, rejectOverride(http.StatusNotFound, "connection_not_found", "connection %q not found", reference)
	}
	if !slices.Contains(types, connection.Type) {
		return p, rejectOverride(http.StatusBadRequest, "connection_type_mismatch",
			"connection %q has type %q; provider %q needs one of %v", reference, connection.Type, p.Provider.Type, types)
	}
	p.Provider.Connection = reference
	return p, nil
}
