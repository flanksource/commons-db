package www

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/flanksource/commons-db/cmd/query/internal/webasset"
	"github.com/flanksource/deps/pkg/webassets"
)

var embeddedAssets fs.FS
var localAssetPin string

func queryAssets() (fs.FS, error) {
	if dir, ok := os.LookupEnv("QUERY_ASSETS_DIR"); ok {
		return openBundle(dir)
	}
	if embeddedAssets != nil {
		return fs.Sub(embeddedAssets, "dist")
	}
	pkg := webasset.Package
	if localAssetPin != "" {
		var ok bool
		pkg.Version, pkg.Integrity, ok = strings.Cut(localAssetPin, ",")
		if !ok || pkg.Version == "" || pkg.Integrity == "" {
			return nil, fmt.Errorf("invalid query web asset pin in this binary")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	bundle, err := webassets.OpenLocal(pkg, webassets.Options{Context: ctx, RecoveryTag: "latest"})
	if err != nil {
		return nil, fmt.Errorf("resolve query web assets from the active pnpm store: %w", err)
	}
	return bundle.Files, nil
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
