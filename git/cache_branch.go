package git

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
)

type CachedBranchOptions struct {
	Repository *Repository
	Branch     string
}

// ResolveCachedBranch resolves a local branch or a previously recorded mirror
// branch. A mirror commit is pinned before returning; this never fetches.
func (c *Cache) ResolveCachedBranch(ctx context.Context, options CachedBranchOptions) (_ LocalRevision, err error) {
	if c == nil || options.Repository == nil {
		return LocalRevision{}, errors.New("git cache and repository are required")
	}
	branch := strings.TrimPrefix(options.Branch, "refs/heads/")
	if err := ValidateBranchName(branch); err != nil {
		return LocalRevision{}, err
	}
	repo := options.Repository
	if directory, local := repo.URL.LocalPath(); local {
		return ResolveLocalRevision(ctx, LocalRevisionOptions{Directory: directory, Revision: "refs/heads/" + branch})
	}
	key := repo.URL.CacheKey()
	paths, err := c.requireMirror(key)
	if errors.Is(err, fs.ErrNotExist) {
		return LocalRevision{}, fmt.Errorf("cached branch %q: %w", branch, ErrRevisionNotFound)
	}
	if err != nil {
		return LocalRevision{}, err
	}
	ctx, unlock, err := paths.lockWrite(ctx)
	if err != nil {
		return LocalRevision{}, err
	}
	defer func() { err = errors.Join(err, unlock()) }()
	revision, err := ResolveLocalRevision(ctx, LocalRevisionOptions{Directory: paths.git, Revision: cacheRefPrefix + key + "/heads/" + branch})
	if err != nil {
		return LocalRevision{}, err
	}
	commits := []string{revision.Commit}
	if pinned, err := paths.usePinned(commits); err != nil || pinned {
		return revision, err
	}
	return revision, paths.pin(ctx, commits)
}
