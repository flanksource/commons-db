// A Bare that mirrors a remote: cloned whole into place, and fetched with the remote's
// credentials in git's environment only.
package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// CloneMirror clones every ref of remote into a new mirror at dir. The clone is made beside dir and
// moved into place once complete, so a clone cut off partway never leaves dir half made.
func CloneMirror(ctx context.Context, dir string, remote *Repository) (_ *Bare, err error) {
	parent := filepath.Dir(dir)
	clone, err := os.MkdirTemp(parent, filepath.Base(dir)+".clone-")
	if err != nil {
		return nil, fmt.Errorf("make a directory to mirror %s in: %w", remote.URL.Redacted(), err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(clone)) }()
	env, cleanup, err := commandEnv(ctx, remote, bareMaintenance...)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	if _, err := run(ctx, command{dir: parent, env: env,
		args: []string{"clone", "--quiet", "--mirror", "--end-of-options", remote.URL.Clone, clone}}); err != nil {
		return nil, fmt.Errorf("mirror %s: %w", remote.URL.Redacted(), err)
	}
	if err := os.Rename(clone, dir); err != nil {
		return nil, fmt.Errorf("move the mirror of %s into place: %w", remote.URL.Redacted(), err)
	}
	return &Bare{Dir: dir}, nil
}

// FetchMirror brings b, a mirror CloneMirror made of remote, up to date with it: every ref remote
// has, and none it deleted.
func (b *Bare) FetchMirror(ctx context.Context, remote *Repository) error {
	env, cleanup, err := commandEnv(ctx, remote, bareMaintenance...)
	if err != nil {
		return err
	}
	defer cleanup()
	if _, err := run(ctx, command{dir: b.Dir, env: env, args: []string{"fetch", "--quiet", "--prune", "origin"}}); err != nil {
		return fmt.Errorf("fetch %s into %s: %w", remote.URL.Redacted(), b.Dir, err)
	}
	return nil
}
