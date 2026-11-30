// Package report renders tabular results to HTML or PDF through facet.
package report

import (
	"context"

	"github.com/flanksource/commons-db/facet"
)

// Render sends the render to the configured server, falling back to the local
// facet binary only when none is configured.
func Render(
	ctx context.Context,
	server facet.Server,
	data any,
	format, srcDir, entryFile string,
) ([]byte, error) {
	req := facet.Request{SrcDir: srcDir, Entry: entryFile, Data: data, Format: format, Timeout: server.Timeout}
	if server.BaseURL != "" {
		return facet.RenderHTTP(ctx, server, req)
	}
	return facet.RenderCLI(ctx, req)
}
