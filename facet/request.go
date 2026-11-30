// Package facet renders React/TSX templates to HTML, PDF or PNG through facet.
//
// facet is a TSX/React to Chromium print pipeline with no Go SDK, so a caller
// either POSTs to a `facet serve` instance (RenderHTTP) or execs the CLI
// (RenderCLI). Prefer the HTTP API whenever a server is configured: it keeps a
// warm Chromium worker pool, which is the difference between a ~1.4s render and
// a ~11s one, and keeps ~1GB of Chromium out of this process.
package facet

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrRendererUnavailable is returned when the facet binary is not installed. It
// is a distinct error so a deployment missing its renderer fails with an install
// hint rather than opaquely on every run.
var ErrRendererUnavailable = errors.New("facet renderer unavailable")

// Server is a facet render service.
type Server struct {
	BaseURL      string
	Token        string
	TimestampURL string

	// Timeout bounds a render whose Request sets none. Zero leaves it bounded by
	// the facet server.
	Timeout time.Duration
}

// Request is one render.
type Request struct {
	// SrcDir is the template directory; Entry is the entry file relative to it.
	SrcDir, Entry string
	Data          any
	// Format is html, pdf or png.
	Format string
	// Runtime names a prebuilt facet runtime (name, name@version or folder).
	// Only the CLI can select one.
	Runtime string
	// Options are extra render options: `--<kebab-key>` flags for the CLI,
	// merged into the options JSON for the server.
	Options map[string]any
	Timeout time.Duration
}

var formats = map[string]bool{"html": true, "pdf": true, "png": true}

func (r Request) validate() error {
	if !formats[r.Format] {
		return fmt.Errorf("facet: unsupported format %q, expected html, pdf or png", r.Format)
	}
	if strings.TrimSpace(r.SrcDir) == "" {
		return fmt.Errorf("facet: template directory is required")
	}
	if strings.TrimSpace(r.Entry) == "" {
		return fmt.Errorf("facet: entry file is required")
	}
	return nil
}
