package git

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/flanksource/commons-db/lease"
)

// pinRefPrefix holds one ref per commit a read retained, so gc keeps it.
const pinRefPrefix = "refs/commons-cache/commits/"

// pinnedCommits is, per mirror (by absolute path), the commits this process
// has seen present and pinned there, so a repeat read skips cat-file and
// update-ref. Maintain forgets the pins it expires; a pin another process
// expired is noticed through its missing pin file. It also holds the commit
// this process last recorded each branch at (recordCacheRef).
var pinnedCommits sync.Map

// recordedBranch keys a branch in a mirror's memory, apart from its commits.
type recordedBranch string

// mirrorPaths locates one repository's cache directory:
//
//	<dir>/mirror.git      the bare mirror
//	<dir>/mirror.lock     shared by reads, exclusive for fetch and ref writes
//	<dir>/pins/<sha>      the pin of <sha>; its mtime is when a read last used it
//
// A pooled mirror also names its pool.git and the Locker of the pool leases.
type mirrorPaths struct {
	dir, git, lock, pins string
	pool                 string
	locks                lease.Locker
	holder               lease.LockOptions
}

func newMirrorPaths(dir string) mirrorPaths {
	return mirrorPaths{dir: dir, git: filepath.Join(dir, "mirror.git"), lock: filepath.Join(dir, "mirror.lock"), pins: filepath.Join(dir, "pins")}
}

func (c *Cache) mirrorPaths(repo *Repository) (mirrorPaths, error) {
	if c.Root == "" {
		return mirrorPaths{}, errors.New("git cache root is required")
	}
	if repo == nil {
		return mirrorPaths{}, errors.New("git repository is required")
	}
	paths := newMirrorPaths(filepath.Join(c.cacheRoot(), repo.URL.CacheKey()))
	return c.withPool(paths, organizationPool(repo.URL))
}

// withPool attaches the named organization pool (none for "") and its Locker.
func (c *Cache) withPool(paths mirrorPaths, name string) (mirrorPaths, error) {
	if name == "" {
		return paths, nil
	}
	locks, err := c.poolLocker()
	if err != nil {
		return paths, err
	}
	holder, err := c.holder()
	if err != nil {
		return paths, err
	}
	paths.pool, paths.locks, paths.holder = c.poolPath(name), locks, lease.LockOptions{Holder: holder}
	return paths, nil
}

func (m mirrorPaths) pinned() (*sync.Map, error) { return mirrorMemory(m.git) }

// mirrorMemory is the pinnedCommits entry of the mirror at dir.
func mirrorMemory(dir string) (*sync.Map, error) {
	key, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	set, _ := pinnedCommits.LoadOrStore(key, &sync.Map{})
	return set.(*sync.Map), nil
}

// usePinned reports whether every commit is known pinned in this process and
// still pinned on disk, refreshing each pin's last use.
func (m mirrorPaths) usePinned(shas []string) (bool, error) {
	set, err := m.pinned()
	if err != nil {
		return false, err
	}
	now := time.Now()
	for _, sha := range shas {
		if _, known := set.Load(sha); !known {
			return false, nil
		}
		err := os.Chtimes(filepath.Join(m.pins, sha), now, now)
		if errors.Is(err, fs.ErrNotExist) {
			set.Delete(sha)
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("refresh pin of %s: %w", sha, err)
		}
	}
	return true, nil
}

// pin writes the pin refs and pin files of shas; the caller holds the
// exclusive mirror lock.
func (m mirrorPaths) pin(ctx context.Context, shas []string) error {
	var updates strings.Builder
	for _, sha := range shas {
		if !fullSHAPattern.MatchString(sha) {
			return fmt.Errorf("pin %q: a full 40-character commit SHA is required", sha)
		}
		fmt.Fprintf(&updates, "update %s%s %s\n", pinRefPrefix, sha, sha)
	}
	if _, err := run(ctx, command{dir: m.git, args: []string{"update-ref", "--stdin"}, stdin: []byte(updates.String())}); err != nil {
		return err
	}
	if err := os.MkdirAll(m.pins, 0o755); err != nil {
		return fmt.Errorf("create pin directory: %w", err)
	}
	set, err := m.pinned()
	if err != nil {
		return err
	}
	for _, sha := range shas {
		if err := os.WriteFile(filepath.Join(m.pins, sha), nil, 0o644); err != nil {
			return fmt.Errorf("record pin of %s: %w", sha, err)
		}
		set.Store(sha, true)
	}
	return nil
}
