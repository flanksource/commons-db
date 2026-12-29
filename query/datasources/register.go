// Package datasources makes the datasource-<type> plugins Query providers: a
// profile's provider.type names the plugin, and its rows are either one table
// or SQL over the plugin's tables.
package datasources

import (
	"context"
	"errors"

	"github.com/flanksource/commons-db/plugin"
	"github.com/flanksource/commons-db/plugin/datasource"
	"github.com/flanksource/commons-db/query"
)

var family = datasource.Family(problem)

// problem refuses the name of a provider that is not itself a plugin.
func problem(typ string) string {
	registered, err := query.GetProvider(typ)
	if err != nil {
		return ""
	}
	if _, ok := registered.(provider); ok {
		return ""
	}
	return "provider " + typ + " is built in, and a plugin cannot replace it"
}

// DefaultSearchPath is this process's own DATASOURCE_PLUGINS_DIR and $PATH.
func DefaultSearchPath() plugin.SearchPath { return family.SearchPath() }

// Discover finds the data source plugins in search, starting none.
func Discover(search plugin.SearchPath) []plugin.Binary { return family.Discover(search) }

// ConnectionTypes are the connections the data source typ can read through, and
// false when typ is no data source.
func ConnectionTypes(ctx context.Context, typ string) ([]string, bool, error) {
	registered, unknown := query.GetProvider(typ)
	p, ok := registered.(provider)
	if unknown != nil || !ok {
		return nil, false, nil
	}
	info, err := p.registry.Info(ctx, typ)
	return info.ConnectionTypes, true, err
}

// Register makes every data source of registry a provider, for this process,
// until release is called. It registers none when one has the name of a built-in
// provider. The caller closes registry.
func Register(registry *datasource.Registry) (release func(), err error) {
	for _, typ := range registry.Types() {
		if taken := problem(typ); taken != "" {
			return nil, errors.New(taken)
		}
	}
	var added []query.Provider
	for _, typ := range registry.Types() {
		p := provider{typ: typ, registry: registry}
		query.RegisterProvider(p)
		added = append(added, p)
	}
	return func() {
		for _, p := range added {
			query.UnregisterProvider(p)
		}
	}, nil
}
