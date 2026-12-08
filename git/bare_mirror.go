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
func CloneMirror(ctx context.Context, dir string, remote *Repository) (*Bare, error) {
	env, cleanup, err := commandEnv(ctx, remote, gitRead, foregroundMaintenance...)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	if err := cloneWhole(ctx, dir, env, "--mirror", "--end-of-options", remote.URL.Clone); err != nil {
		return nil, fmt.Errorf("mirror %s: %w", remote.URL.Redacted(), err)
	}
	return &Bare{Dir: dir}, nil
}

// cloneWhole runs git clone with args into a directory beside dir, and moves it to dir once the
// clone completes.
func cloneWhole(ctx context.Context, dir string, env []string, args ...string) (err error) {
	parent := filepath.Dir(dir)
	clone, err := os.MkdirTemp(parent, filepath.Base(dir)+".clone-")
	if err != nil {
		return fmt.Errorf("make a directory to clone into beside %s: %w", dir, err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(clone)) }()
	if _, err := run(ctx, command{dir: parent, env: env, args: append(append([]string{"clone", "--quiet"}, args...), clone)}); err != nil {
		return err
	}
	if err := os.Rename(clone, dir); err != nil {
		return fmt.Errorf("move the clone into %s: %w", dir, err)
	}
	return nil
}

// FetchMirror brings b, a mirror CloneMirror made of remote, up to date with it: every ref remote
// has, and none it deleted. It fetches from remote's URL as it is now, so a remote that moved, such
// as a renamed repository, is fetched where it went.
func (b *Bare) FetchMirror(ctx context.Context, remote *Repository) error {
	env, cleanup, err := commandEnv(ctx, remote, gitRead, foregroundMaintenance...)
	if err != nil {
		return err
	}
	defer cleanup()
	if _, err := run(ctx, command{dir: b.Dir, args: []string{"remote", "set-url", "--end-of-options", "origin", remote.URL.Clone}}); err != nil {
		return fmt.Errorf("point %s's origin at %s: %w", b.Dir, remote.URL.Redacted(), err)
	}
	if _, err := run(ctx, command{dir: b.Dir, env: env, args: []string{"fetch", "--quiet", "--prune", "origin"}}); err != nil {
		return fmt.Errorf("fetch %s into %s: %w", remote.URL.Redacted(), b.Dir, err)
	}
	return nil
}
