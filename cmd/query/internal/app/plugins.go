package app

import (
	"context"
	"fmt"
	"time"

	"github.com/flanksource/commons-db/connection/plugin"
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

// Close stops the connection plugins the app started.
func (a *App) Close() error { return ClosePlugins(a.plugins) }
