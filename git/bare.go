// Bare repositories a server keeps on disk itself, such as a mirror of a remote or a repository
// pushed to it: read and written with git, without a worktree.
package git

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// Bare is the bare repository at Dir. Unlike the cache's mirrors, which only Maintain maintains,
// git maintains a Bare as it writes to it, as it would any repository: a write that leaves it due
// for maintenance runs that maintenance before it returns, never in the background, so no git
// outlives the command that started it and none holds a lock the caller can't see.
type Bare struct{ Dir string }

// foregroundMaintenance turns git's automatic maintenance back on, in the foreground: gc.auto is git's
// own default threshold.
var foregroundMaintenance = []configPair{
	{"gc.auto", "6700"}, {"maintenance.auto", "true"}, {"gc.autoDetach", "false"}, {"maintenance.autoDetach", "false"},
}

func (b *Bare) git(ctx context.Context, args ...string) (string, error) {
	return run(ctx, command{dir: b.Dir, env: baseEnv(foregroundMaintenance...), args: args})
}

// Resolve is the commit rev names in b. A rev that names no commit is ErrRevisionNotFound.
func (b *Bare) Resolve(ctx context.Context, rev string) (string, error) {
	if err := ValidateRevision(rev); err != nil {
		return "", err
	}
	sha, err := b.git(ctx, "rev-parse", "--verify", "--quiet", "--end-of-options", rev+"^{commit}")
	if exitCode(err) == 1 {
		return "", fmt.Errorf("%w: %s in %s", ErrRevisionNotFound, rev, b.Dir)
	}
	if err != nil {
		return "", fmt.Errorf("resolve %s in %s: %w", rev, b.Dir, err)
	}
	return sha, nil
}

// DefaultBranch is the branch b's HEAD names.
func (b *Bare) DefaultBranch(ctx context.Context) (string, error) {
	branch, err := b.git(ctx, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil {
		return "", fmt.Errorf("read the default branch of %s: %w", b.Dir, err)
	}
	return branch, nil
}

// Branches are b's branch names, sorted.
func (b *Bare) Branches(ctx context.Context) ([]string, error) {
	out, err := b.git(ctx, "for-each-ref", "--sort=refname", "--format=%(refname:strip=2)", "refs/heads")
	if err != nil {
		return nil, fmt.Errorf("list the branches of %s: %w", b.Dir, err)
	}
	return lines(out), nil
}

// BranchesContaining are the branches matching pattern (a ref pattern under refs/heads/) whose
// history contains commit, with their tips.
func (b *Bare) BranchesContaining(ctx context.Context, commit, pattern string) ([]Ref, error) {
	if err := ValidateRevision(commit); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(pattern, "refs/heads/") {
		return nil, fmt.Errorf("branch pattern %q is not under refs/heads/", pattern)
	}
	out, err := b.git(ctx, "for-each-ref", "--contains="+commit, "--format=%(objectname) %(refname)", pattern)
	if err != nil {
		return nil, fmt.Errorf("list the branches of %s containing %s: %w", b.Dir, commit, err)
	}
	var refs []Ref
	for _, line := range lines(out) {
		sha, full, _ := strings.Cut(line, " ")
		refs = append(refs, Ref{Name: strings.TrimPrefix(full, "refs/heads/"), FullName: full, SHA: sha, Kind: RefBranch})
	}
	return refs, nil
}

// Subjects are the subjects of the commits in head and not in base, oldest first.
func (b *Bare) Subjects(ctx context.Context, base, head string) ([]string, error) {
	if err := validateRevisions(base, head); err != nil {
		return nil, err
	}
	out, err := b.git(ctx, "log", "--reverse", "--format=%s", "--end-of-options", base+".."+head, "--")
	if err != nil {
		return nil, fmt.Errorf("list the commits %s..%s of %s: %w", base, head, b.Dir, err)
	}
	return lines(out), nil
}

// MergeBase is where the histories of a and c meet; two commits that share no history are
// ErrUnrelatedHistories.
func (b *Bare) MergeBase(ctx context.Context, a, c string) (string, error) {
	if err := validateRevisions(a, c); err != nil {
		return "", err
	}
	sha, err := mergeBase(ctx, b.Dir, a, c)
	if err != nil {
		return "", fmt.Errorf("find where %s and %s meet in %s: %w", a, c, b.Dir, err)
	}
	return sha, nil
}

// IsAncestor reports whether ancestor is in descendant's history. A commit b doesn't have is an
// error, not false.
func (b *Bare) IsAncestor(ctx context.Context, ancestor, descendant string) (bool, error) {
	if err := validateRevisions(ancestor, descendant); err != nil {
		return false, err
	}
	_, err := b.git(ctx, "merge-base", "--is-ancestor", "--end-of-options", ancestor, descendant)
	switch {
	case err == nil:
		return true, nil
	case exitCode(err) == 1:
		return false, nil
	default:
		return false, fmt.Errorf("check whether %s is an ancestor of %s in %s: %w", ancestor, descendant, b.Dir, err)
	}
}

// ChangedPaths are the paths that differ between base and head, a rename being its old and new
// path.
func (b *Bare) ChangedPaths(ctx context.Context, base, head string) ([]string, error) {
	if err := validateRevisions(base, head); err != nil {
		return nil, err
	}
	out, err := runBytes(ctx, command{dir: b.Dir, env: baseEnv(foregroundMaintenance...),
		args: []string{"diff", "--name-only", "-z", "--no-renames", "--end-of-options", base, head, "--"}})
	if err != nil {
		return nil, fmt.Errorf("list the paths %s..%s of %s changed: %w", base, head, b.Dir, err)
	}
	var paths []string
	for _, path := range strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		if path != "" {
			paths = append(paths, path)
		}
	}
	return paths, nil
}

// UpdateRef puts ref, a full ref name, at sha, a full commit SHA.
func (b *Bare) UpdateRef(ctx context.Context, ref, sha string) error {
	if err := validateFullRef(ref); err != nil {
		return err
	}
	if !fullSHAPattern.MatchString(sha) {
		return fmt.Errorf("put %s at %q: not a full commit SHA", ref, sha)
	}
	if _, err := b.git(ctx, "update-ref", ref, sha); err != nil {
		return fmt.Errorf("put %s of %s at %s: %w", ref, b.Dir, sha, err)
	}
	return nil
}

// DeleteRef deletes ref, a full ref name.
func (b *Bare) DeleteRef(ctx context.Context, ref string) error {
	if err := validateFullRef(ref); err != nil {
		return err
	}
	if _, err := b.git(ctx, "update-ref", "-d", ref); err != nil {
		return fmt.Errorf("delete %s of %s: %w", ref, b.Dir, err)
	}
	return nil
}

func validateRevisions(revs ...string) error {
	for _, rev := range revs {
		if err := ValidateRevision(rev); err != nil {
			return err
		}
	}
	return nil
}

func validateFullRef(ref string) error {
	if !strings.HasPrefix(ref, "refs/") {
		return fmt.Errorf("ref %q is not a full ref name under refs/", ref)
	}
	return ValidateRevision(ref)
}

// exitCode is the exit code of the git err reports, or -1 when err isn't a git exiting.
func exitCode(err error) int {
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		return exit.ExitCode()
	}
	return -1
}
