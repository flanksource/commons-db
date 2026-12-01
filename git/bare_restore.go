// Restoring paths in a Bare: a commit on top of one commit that puts some paths back as they were at
// another, written through a temporary index, with no worktree.
package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// RestoreOptions configures Bare.Restore. Head is the commit the new commit goes on; Paths are put
// back as they were at Base, and removed when Base didn't have them. Author is the new commit's
// author and committer.
type RestoreOptions struct {
	Head, Base string
	Paths      []string
	Message    string
	Author     Signature
}

// Restore writes a commit on Head whose tree is Head's with Paths as they were at Base, and returns
// it. No ref moves.
func (b *Bare) Restore(ctx context.Context, options RestoreOptions) (_ string, err error) {
	if err := validateRevisions(options.Head, options.Base); err != nil {
		return "", err
	}
	if len(options.Paths) == 0 {
		return "", errors.New("restore needs at least one path")
	}
	if strings.TrimSpace(options.Message) == "" {
		return "", errors.New("restore needs a commit message")
	}
	author, err := options.Author.env()
	if err != nil {
		return "", err
	}
	scratch, err := os.MkdirTemp("", "commons-restore-")
	if err != nil {
		return "", fmt.Errorf("make an index to restore paths in: %w", err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(scratch)) }()
	// update-index refuses to run without a work tree; the empty one is never read.
	env := append(append(baseEnv(foregroundMaintenance...), author...),
		"GIT_INDEX_FILE="+filepath.Join(scratch, "index"), "GIT_WORK_TREE="+scratch)
	git := func(stdin []byte, args ...string) (string, error) {
		return run(ctx, command{dir: b.Dir, env: env, stdin: stdin, args: args})
	}
	if _, err := git(nil, "read-tree", "--end-of-options", options.Head); err != nil {
		return "", fmt.Errorf("read the tree of %s: %w", options.Head, err)
	}
	for _, path := range options.Paths {
		entry, err := git(nil, "ls-tree", "--end-of-options", options.Base, "--", path)
		if err != nil {
			return "", fmt.Errorf("read %s at %s: %w", path, options.Base, err)
		}
		if entry == "" {
			_, err = git(nil, "update-index", "--force-remove", "--", path)
		} else {
			// "<mode> <type> <object>\t<path>"
			fields := strings.Fields(entry)
			_, err = git(nil, "update-index", "--add", "--cacheinfo", fields[0]+","+fields[2]+","+path)
		}
		if err != nil {
			return "", fmt.Errorf("put %s back as it was at %s: %w", path, options.Base, err)
		}
	}
	tree, err := git(nil, "write-tree")
	if err != nil {
		return "", fmt.Errorf("write the tree restoring %s: %w", strings.Join(options.Paths, ", "), err)
	}
	commit, err := git([]byte(options.Message), "commit-tree", tree, "-p", options.Head, "-F", "-")
	if err != nil {
		return "", fmt.Errorf("commit the tree restoring %s: %w", strings.Join(options.Paths, ", "), err)
	}
	return commit, nil
}
