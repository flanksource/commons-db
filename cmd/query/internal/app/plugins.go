package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/flanksource/commons-db/connection/plugin"
	"github.com/flanksource/commons-db/plugin/datasource"
	"github.com/flanksource/commons-db/query/datasources"
)

// pluginStopTimeout bounds releasing the plugins' leases on the way out.
const pluginStopTimeout = 10 * time.Second

// OpenPlugins finds the connection plugins on this host, starting none. The
// caller closes them with ClosePlugins.
func OpenPlugins() *plugin.Registry {
	return plugin.Open(plugin.Options{Host: "query", Binaries: plugin.Discover(plugin.DefaultSearchPath())})
}

// ClosePlugins releases the credentials registry still holds and stops its
// plugins. It takes no context, as the command's has often ended by then.
func ClosePlugins(registry *plugin.Registry) error {
	ctx, cancel := context.WithTimeout(context.Background(), pluginStopTimeout)
	defer cancel()
	if err := registry.Close(ctx); err != nil {
		return fmt.Errorf("stop connection plugins: %w", err)
	}
	return nil
}

// openDataSources makes the data source plugins on this host providers, starting
// none, and returns what undoes it.
func openDataSources() (func() error, error) {
	registry := datasource.Open(datasource.Options{Host: "query", Binaries: datasources.Discover(datasources.DefaultSearchPath())})
	release, err := datasources.Register(registry)
	if err != nil {
		return nil, err
	}
	return func() error {
		release()
		if err := registry.Close(); err != nil {
			return fmt.Errorf("stop data source plugins: %w", err)
		}
		return nil
	}, nil
}

// Close stops the plugins the app started. Its data sources go first, as they
// may be reading through a connection plugin's credentials.
func (a *App) Close() error { return errors.Join(a.closeSources(), ClosePlugins(a.plugins)) }
