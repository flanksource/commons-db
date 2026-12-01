package git

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// MaintainOptions configures Cache.Maintain. PinTTL is how long a commit pin
// survives without a read using it. Owners limits maintenance to those
// mirrors (cache keys owning a mirror); empty maintains every mirror.
type MaintainOptions struct {
	PinTTL time.Duration
	Owners []string
}

// Maintain removes, in every mirror under Root whose worktrees are idle, the
// lock files a killed git left, expires the commit pins no read has used for
// PinTTL, then runs git's gc task, each mirror under its exclusive lock. A pin's last use is its pin file's mtime, refreshed by every read
// (the ref itself points at the commit, whose date says nothing of use); a
// pin ref without a pin file has not been read since pin files existed and
// expires. A Tree keeps no pin fresh while open, so PinTTL must exceed the
// longest a Tree stays open. A full sweep (no Owners) then imports and
// removes the pre-v2 entries under Root (migrateLegacy) and maintains every
// organization pool (maintainPool); an import failure leaves that entry in
// place and fails Maintain after the rest of the sweep ran.
func (c *Cache) Maintain(ctx context.Context, options MaintainOptions) error {
	if err := c.maintainMirrors(ctx, options); err != nil {
		return err
	}
	if len(options.Owners) > 0 {
		return nil
	}
	legacy := c.migrateLegacy(ctx)
	return errors.Join(legacy, c.maintainPools(ctx))
}

func (c *Cache) maintainMirrors(ctx context.Context, options MaintainOptions) error {
	if c.Root == "" {
		return errors.New("git cache root is required")
	}
	if options.PinTTL <= 0 {
		return fmt.Errorf("maintain git cache: pin TTL must be positive, got %s", options.PinTTL)
	}
	root, err := os.OpenRoot(c.cacheRoot())
	if errors.Is(err, fs.ErrNotExist) && len(options.Owners) == 0 {
		return nil
	}
	if err != nil {
		return fmt.Errorf("maintain git cache %s: %w", c.Root, err)
	}
	defer root.Close()
	owners := options.Owners
	if len(owners) == 0 {
		entries, err := os.ReadDir(c.cacheRoot())
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("maintain git cache %s: %w", c.Root, err)
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			if _, err := root.Stat(filepath.Join(entry.Name(), "mirror.git", "HEAD")); err == nil {
				owners = append(owners, entry.Name())
			} else if !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("maintain git mirror %s: %w", entry.Name(), err)
			}
		}
	}
	cutoff := time.Now().Add(-options.PinTTL)
	for _, owner := range owners {
		if owner == "." || !filepath.IsLocal(owner) || owner != filepath.Base(owner) {
			return fmt.Errorf("maintain git cache: invalid mirror %q", owner)
		}
		if _, err := root.Stat(filepath.Join(owner, "mirror.git", "HEAD")); err != nil {
			return fmt.Errorf("maintain git mirror %s: %w", owner, err)
		}
		paths := newMirrorPaths(filepath.Join(c.cacheRoot(), owner))
		if err := maintainMirror(ctx, paths, cutoff); err != nil {
			return fmt.Errorf("maintain git mirror %s: %w", paths.git, err)
		}
	}
	return nil
}

func maintainMirror(ctx context.Context, paths mirrorPaths, cutoff time.Time) (err error) {
	lock, err := acquire(ctx, paths.lock, "mirror lock", exclusiveLock)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Unlock()) }()
	if err := removeStaleLocks(paths); err != nil {
		return err
	}
	if err := expirePins(ctx, paths, cutoff); err != nil {
		return err
	}
	_, err = run(ctx, command{dir: paths.git, args: []string{"maintenance", "run", "--task=gc", "--quiet"}})
	return err
}

// removeStaleLocks deletes the lock files a killed git left in the mirror, which would fail its
// garbage collection and every later write, when no git can hold them: the caller holds the
// mirror's lock exclusively, so no fetch, pin or read runs, and no worktree is leased, so no
// worktree commit, branch or tag writes the mirror's refs. A mirror with a leased worktree keeps
// its locks until a later Maintain finds it idle.
func removeStaleLocks(paths mirrorPaths) (err error) {
	leases, err := lockIdleWorktrees(filepath.Join(paths.dir, "worktrees"))
	if errors.Is(err, ErrCacheBusy) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, unlockWorktrees(leases)) }()
	return RemoveLocks(paths.git)
}

func expirePins(ctx context.Context, paths mirrorPaths, cutoff time.Time) error {
	refs, err := run(ctx, command{dir: paths.git, args: []string{"for-each-ref", "--format=%(refname)", pinRefPrefix}})
	if err != nil {
		return err
	}
	set, err := paths.pinned()
	if err != nil {
		return err
	}
	var deletes strings.Builder
	for _, ref := range lines(refs) {
		sha := strings.TrimPrefix(ref, pinRefPrefix)
		pin := filepath.Join(paths.pins, sha)
		info, err := os.Stat(pin)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err == nil && !info.ModTime().Before(cutoff) {
			continue
		}
		set.Delete(sha)
		if err := os.Remove(pin); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		fmt.Fprintf(&deletes, "delete %s\n", ref)
	}
	if deletes.Len() == 0 {
		return nil
	}
	_, err = run(ctx, command{dir: paths.git, args: []string{"update-ref", "--stdin"}, stdin: []byte(deletes.String())})
	return err
}
