package git

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

// Checkout is a local Git checkout as one read of it reports: its root, HEAD and origin, the
// paths Git reports changed, the paths visible beneath the directory read, and the worktree
// fingerprint of that state. Every value comes from the same status, so they agree.
type Checkout struct {
	// Root is the repository's top level, with symlinks resolved.
	Root string
	// Head is the full commit ID of HEAD, empty in a repository without commits.
	Head string
	// Origin is remote.origin.url, empty when the repository has no origin.
	Origin string
	// Changes are the paths, relative to Root and slash-separated, Git reports modified, staged,
	// deleted, conflicted or untracked, sorted. A rename reports both paths; an ignored file is no
	// change.
	Changes []string
	// Visible are the tracked and unignored paths beneath the directory read.
	Visible VisiblePaths
	// Fingerprint is WorktreeFingerprint of Root.
	Fingerprint Fingerprint
}

// ReadCheckout reads the checkout holding directory. Its ignore rules are the ones
// ListVisiblePaths applies, the user-global core.excludesFile included, so a file ignored there
// is neither a change nor part of the fingerprint. A directory outside any repository fails with
// ErrNotRepository.
func ReadCheckout(ctx context.Context, directory string) (Checkout, error) {
	canonical, err := canonicalDirectory(directory)
	if err != nil {
		return Checkout{}, err
	}
	root, err := repositoryRoot(ctx, canonical)
	if err != nil {
		return Checkout{}, err
	}
	env, err := visibilityEnvironment(ctx, canonical)
	if err != nil {
		return Checkout{}, err
	}
	status, err := readStatus(ctx, root, env)
	if err != nil {
		return Checkout{}, err
	}
	fingerprint, err := fingerprintStatus(ctx, status)
	if err != nil {
		return Checkout{}, err
	}
	visible, err := listVisible(ctx, canonical, env)
	if err != nil {
		return Checkout{}, err
	}
	origin, err := run(ctx, command{dir: root, args: []string{"config", "--default", "", "--get", "remote.origin.url"}})
	if err != nil {
		return Checkout{}, fmt.Errorf("read the origin of %q: %w", root, err)
	}
	changes := make([]string, 0, len(status.records))
	for _, record := range status.records {
		changes = append(changes, record.path)
		if record.original != "" {
			changes = append(changes, record.original)
		}
	}
	slices.Sort(changes)
	return Checkout{Root: root, Head: status.head, Origin: origin, Changes: slices.Compact(changes), Visible: visible, Fingerprint: fingerprint}, nil
}

// ChangedUnder reports whether a change lies at or beneath directory, an absolute path in the
// checkout. A directory outside Root holds none of its changes.
func (c Checkout) ChangedUnder(directory string) bool {
	relative, err := filepath.Rel(c.Root, directory)
	if err != nil || (relative != "." && !filepath.IsLocal(relative)) {
		return false
	}
	if relative == "." {
		return len(c.Changes) > 0
	}
	prefix := filepath.ToSlash(relative)
	return slices.ContainsFunc(c.Changes, func(change string) bool {
		return change == prefix || strings.HasPrefix(change, prefix+"/")
	})
}

func canonicalDirectory(directory string) (string, error) {
	absolute, err := filepath.Abs(directory)
	if err != nil {
		return "", fmt.Errorf("resolve Git directory %q: %w", directory, err)
	}
	canonical, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", fmt.Errorf("canonicalize Git directory %q: %w", absolute, err)
	}
	return canonical, nil
}

// repositoryRoot is the top level of the repository holding directory, with symlinks resolved.
func repositoryRoot(ctx context.Context, directory string) (string, error) {
	root, err := run(ctx, command{dir: directory, args: []string{"rev-parse", "--show-toplevel"}})
	if err != nil {
		// git 2.56+ reports a .git file whose gitdir is gone (a pruned linked
		// worktree) as an invalid gitfile rather than "not a git repository".
		if strings.Contains(err.Error(), ErrNotRepository.Error()) || strings.Contains(err.Error(), "gitfile does not point to a valid repository") {
			return "", fmt.Errorf("%w: %w", ErrNotRepository, err)
		}
		return "", fmt.Errorf("find Git repository for %q: %w", directory, err)
	}
	return filepath.EvalSymlinks(root)
}
