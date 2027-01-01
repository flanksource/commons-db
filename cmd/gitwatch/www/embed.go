// Package www is gitwatch's page.
package www

import (
	"embed"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httputil"
	"net/url"
)

//go:embed assets
var assets embed.FS

// Handler serves the built page, or in dev what Vite serves at 127.0.0.1:5174.
func Handler(dev bool) (http.Handler, error) {
	if dev {
		target := &url.URL{Scheme: "http", Host: "127.0.0.1:5174"}
		return &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(target) }}, nil
	}
	dist, err := fs.Sub(assets, "assets/dist")
	if err != nil {
		return nil, err
	}
	if _, err := fs.Stat(dist, "index.html"); err != nil {
		return nil, fmt.Errorf("the page is not built, run make build in cmd/gitwatch: %w", err)
	}
	return http.FileServerFS(dist), nil
}
