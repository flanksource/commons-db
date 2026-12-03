// Package www embeds the built clicky-ui single-page app and serves it with an
// index.html fallback for client-side routes. The real assets are produced by
// `vite build` into dist/, which is gitignored: run `make ui-build` (or
// `task www:build`) before a source checkout compiles. Release tags point at a
// commit off main that carries the built dist/, so module consumers compile.
package www

import (
	"bytes"
	"embed"
	"fmt"
	"html"
	"io/fs"
	"net/http"
	"net/url"
	"strings"

	"github.com/flanksource/commons-db/cmd/query/profiles"
	"github.com/flanksource/commons-db/tracing"
)

//go:generate pnpm build

//go:embed dist
var distFS embed.FS

// baseTag is index.html's <base>, which the app resolves its assets, its API
// and its routes against. Serving the page rewrites it to the path the app is
// mounted at, so one build serves at / and under a host's prefix alike.
const baseTag = `<base href="/" />`

// Handler returns an http.Handler that serves the embedded SPA. Existing files
// under dist/ are served directly; unknown non-asset paths fall back to
// index.html so client-side routing works. GET /traces/{kind} links to a
// trace window (?stream, ?afterSeq, ?toSeq) and redirects to the app's page
// for the kind's result profile, so a host links to a window without knowing
// how the app names its pages.
//
// The app may be mounted under a prefix the host strips (http.StripPrefix):
// index.html is then served with its <base> at that prefix, read from the
// difference between the path the client asked for and the one left here. A
// host serving it over a trace store (traceserve.Handler) routes /api/ to the
// store under the same prefix and everything else here.
func Handler() (http.Handler, error) {
	dist, err := fs.Sub(distFS, "dist")
	if err != nil {
		return nil, err
	}
	index, err := fs.ReadFile(dist, "index.html")
	if err != nil {
		return nil, err
	}
	if !bytes.Contains(index, []byte(baseTag)) {
		return nil, fmt.Errorf("query app index.html has no %s to mount it by; rebuild www", baseTag)
	}
	fileServer := http.FileServer(http.FS(dist))

	mux := http.NewServeMux()
	mux.HandleFunc("GET /traces/{kind}", openTrace)
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		if p != "" && p != "index.html" {
			if f, err := dist.Open(p); err == nil {
				_ = f.Close()
				fileServer.ServeHTTP(w, r)
				return
			}
			if strings.HasPrefix(p, "assets/") {
				http.NotFound(w, r)
				return
			}
		}
		serveIndex(w, r, index)
	}))
	return mux, nil
}

// openTrace sends /traces/{kind}?stream&afterSeq&toSeq on to the app's page
// for the kind's result profile with the same query. The redirect is
// relative, so it stays under the path the host mounted the app at.
func openTrace(w http.ResponseWriter, r *http.Request) {
	target := "../" + profiles.SurfaceKey(tracing.ProfilePrefix+r.PathValue("kind"))
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	w.Header().Set("Location", target)
	w.WriteHeader(http.StatusFound)
}

func serveIndex(w http.ResponseWriter, r *http.Request, index []byte) {
	mount, err := mountPath(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	page := bytes.Replace(index, []byte(baseTag), []byte(`<base href="`+html.EscapeString(mount)+`/" />`), 1)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(page)
}

// mountPath is the prefix a host stripped before r reached the app: what the
// client asked for, less the path left. Empty when the app is served at /.
func mountPath(r *http.Request) (string, error) {
	if r.RequestURI == "" {
		return "", nil
	}
	requested, err := url.ParseRequestURI(r.RequestURI)
	if err != nil {
		return "", fmt.Errorf("parse request URI %q: %w", r.RequestURI, err)
	}
	asked, left := requested.EscapedPath(), r.URL.EscapedPath()
	if !strings.HasSuffix(asked, left) {
		return "", fmt.Errorf("query app mounted at an unknown prefix: %q was asked for, %q is left", asked, left)
	}
	return strings.TrimSuffix(strings.TrimSuffix(asked, left), "/"), nil
}
