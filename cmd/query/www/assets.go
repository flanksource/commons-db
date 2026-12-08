package www

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

var embeddedAssets fs.FS

func queryAssets() (fs.FS, error) {
	if dir, ok := os.LookupEnv("QUERY_ASSETS_DIR"); ok {
		return openBundle(dir)
	}
	if embeddedAssets != nil {
		return fs.Sub(embeddedAssets, "dist")
	}
	if _, err := os.Stat("cmd/query/www/package.json"); err == nil {
		return openBundle("cmd/query/www/dist")
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("locate query assets: %w", err)
	}
	return openBundle("www/dist")
}

func openBundle(dir string) (fs.FS, error) {
	if dir == "" {
		return nil, errors.New("QUERY_ASSETS_DIR is set but empty")
	}
	info, err := os.Stat(filepath.Join(dir, "index.html"))
	if err != nil {
		return nil, fmt.Errorf("open query assets in %q: %w (fetch or build the query UI, or use serve --dev)", dir, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("query assets at %q require a regular index.html", dir)
	}
	return bundleDir(dir), nil
}

type bundleDir string

func (dir bundleDir) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	return os.OpenInRoot(string(dir), filepath.FromSlash(name))
}
