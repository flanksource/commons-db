// Package virtual is a registry of connections a host answers from its own
// configuration rather than from stored rows: connection://<namespace>/<name>
// references resolved per request, any of which can be the default a profile
// with no connection of its own runs against.
package virtual

import (
	"fmt"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/query/schema"
)

// Entry is one virtual connection.
type Entry struct {
	// Reference is the connection://<namespace>/<name> the entry answers.
	Reference string
	// Type is the models.ConnectionType* of the connection Resolve returns.
	Type string
	// Default makes the entry the connection a provider that can use Type runs
	// against when its profile names none. At most one entry per Type.
	Default bool
	// Resolve answers the connection for the request ctx carries.
	Resolve func(ctx dbcontext.Context) (*models.Connection, error)
}

// Registry is a set of virtual connections.
type Registry struct {
	entries []Entry
}

// New validates entries: each needs a reference, a type and a Resolve, no two
// may share a reference, and no two defaults may share a type.
func New(entries ...Entry) (*Registry, error) {
	references := map[string]bool{}
	defaults := map[string]string{}
	for _, entry := range entries {
		switch {
		case entry.Reference == "":
			return nil, fmt.Errorf("virtual connection of type %q has no reference", entry.Type)
		case entry.Type == "":
			return nil, fmt.Errorf("virtual connection %s has no type", entry.Reference)
		case entry.Resolve == nil:
			return nil, fmt.Errorf("virtual connection %s has no resolver", entry.Reference)
		case references[entry.Reference]:
			return nil, fmt.Errorf("virtual connection %s is registered twice", entry.Reference)
		}
		references[entry.Reference] = true
		if !entry.Default {
			continue
		}
		if other, ok := defaults[entry.Type]; ok {
			return nil, fmt.Errorf("virtual connections %s and %s are both the default %s connection", other, entry.Reference, entry.Type)
		}
		defaults[entry.Type] = entry.Reference
	}
	return &Registry{entries: append([]Entry(nil), entries...)}, nil
}

// Attach makes ctx resolve the registry's references, passing every other one
// to the resolver ctx already had, and default a provider with no connection to
// the registry's default for a type it can use.
func (r *Registry) Attach(ctx dbcontext.Context) dbcontext.Context {
	next := ctx.ConnectionResolver()
	return ctx.WithConnectionResolver(func(ctx dbcontext.Context, reference string) (*models.Connection, error) {
		for _, entry := range r.entries {
			if entry.Reference == reference {
				connection, err := entry.Resolve(ctx)
				if err != nil {
					return nil, fmt.Errorf("resolve %s: %w", reference, err)
				}
				return connection, nil
			}
		}
		if next == nil {
			return nil, nil
		}
		return next(ctx, reference)
	}).WithConnectionDefaults(r.defaultFor)
}

// defaultFor is the default entry of the first connection type, in the
// provider's own order of preference, that has one; "" when none does.
func (r *Registry) defaultFor(_ dbcontext.Context, providerType string) (string, error) {
	types, _ := schema.ProviderConnectionTypes(providerType)
	for _, connectionType := range types {
		for _, entry := range r.entries {
			if entry.Default && entry.Type == connectionType {
				return entry.Reference, nil
			}
		}
	}
	return "", nil
}
