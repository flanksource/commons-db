// A read-only working tree a server keeps of a local repository: brought to one commit, detached,
// with symlinks checked out as plain files so nothing in it reads outside it.
package git

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// SyncDetached brings the working tree at dir to sha, a commit of the local repository source,
// detached, discarding any change in it. dir is cloned from source on first use (whole, or not at
// all) and fetched from it after; the lock files a killed git left in it are removed first, so
// no other git may run in dir meanwhile. Symlinks are checked out as plain files holding their
// target.
func SyncDetached(ctx context.Context, dir, source, sha string) error {
	if err := ValidateRevision(sha); err != nil {
		return err
	}
	env := baseEnv(foregroundMaintenance...)
	_, err := os.Stat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := cloneWhole(ctx, dir, env, "--no-checkout", "--config", "core.symlinks=false", "--end-of-options", source); err != nil {
			return fmt.Errorf("clone %s into %s: %w", source, dir, err)
		}
	case err != nil:
		return fmt.Errorf("read the working tree %s: %w", dir, err)
	default:
		if err := RemoveLocks(filepath.Join(dir, ".git")); err != nil {
			return err
		}
		if _, err := run(ctx, command{dir: dir, env: env,
			args: []string{"fetch", "--quiet", "--prune", "--end-of-options", source, "+refs/heads/*:refs/remotes/origin/*"}}); err != nil {
			return fmt.Errorf("fetch %s into %s: %w", source, dir, err)
		}
	}
	if _, err := run(ctx, command{dir: dir, env: env, args: []string{"checkout", "--quiet", "--force", "--detach", "--end-of-options", sha}}); err != nil {
		return fmt.Errorf("check out %s in %s: %w", sha, dir, err)
	}
	return nil
}
