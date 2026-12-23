package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ErrRemoteNotConfigured is a remote name the local repository does not configure.
var ErrRemoteNotConfigured = errors.New("remote is not configured")

// LocalLogOptions names the local repository holding Directory and how many of HEAD's newest commits
// to list.
type LocalLogOptions struct {
	Directory string
	Limit     int
}

// LocalLog lists HEAD and its ancestors nearest first, at most Limit of them, without their files.
func LocalLog(ctx context.Context, options LocalLogOptions) ([]Commit, error) {
	if options.Limit <= 0 {
		return nil, fmt.Errorf("%w: a local log requires a positive limit", ErrInvalidSource)
	}
	out, err := run(ctx, command{dir: options.Directory, args: []string{"log", "-n", strconv.Itoa(options.Limit), logFormat}})
	if err != nil {
		return nil, err
	}
	return parseLog(out, func(*Commit, string) error { return nil })
}

// LocalParents is Revision's parents in the local repository holding Directory, first parent first;
// a root commit has none.
func LocalParents(ctx context.Context, options LocalRevisionOptions) ([]string, error) {
	out, err := run(ctx, command{dir: options.Directory, args: []string{"rev-list", "--parents", "-n", "1", "--end-of-options", options.Revision, "--"}})
	if err != nil {
		return nil, err
	}
	fields := strings.Fields(out)
	if len(fields) == 0 {
		return nil, fmt.Errorf("%w: %q has no commit record", ErrRevisionNotFound, options.Revision)
	}
	return fields[1:], nil
}

// LocalBranches lists the local and remote-tracking branches of the repository holding directory,
// leaving out a remote's symbolic HEAD. Name is the short name (main, origin/main).
func LocalBranches(ctx context.Context, directory string) ([]Ref, error) {
	out, err := run(ctx, command{dir: directory, args: []string{"for-each-ref", "--format=%(refname:short)%00%(refname)%00%(objectname)%00%(symref)", "refs/heads", "refs/remotes"}})
	if err != nil {
		return nil, err
	}
	branches := []Ref{}
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\x00")
		if len(fields) != 4 {
			return nil, fmt.Errorf("invalid git branch row %q", line)
		}
		if fields[3] != "" {
			continue
		}
		branches = append(branches, Ref{Name: fields[0], FullName: fields[1], SHA: fields[2], Kind: RefBranch})
	}
	return branches, nil
}

// LocalOrigin is remote.origin.url of the repository holding directory, empty when it has none.
func LocalOrigin(ctx context.Context, directory string) (string, error) {
	return run(ctx, command{dir: directory, args: []string{"config", "--default", "", "--get", "remote.origin.url"}})
}

// LocalRevisionSet is a revision spec's expansion: the commits it includes and the ones it
// excludes, in the order git rev-parse names them.
type LocalRevisionSet struct {
	Include []string
	Exclude []string
}

// ExpandLocalRevisions expands Revision, a commit, range (A..B) or symmetric difference (A...B), as
// git rev-parse --revs-only does in the local repository holding Directory.
func ExpandLocalRevisions(ctx context.Context, options LocalRevisionOptions) (LocalRevisionSet, error) {
	out, err := run(ctx, command{dir: options.Directory, args: []string{"rev-parse", "--revs-only", "--end-of-options", options.Revision}})
	if err != nil {
		return LocalRevisionSet{}, err
	}
	var set LocalRevisionSet
	for _, commit := range strings.Fields(out) {
		if excluded, found := strings.CutPrefix(commit, "^"); found {
			set.Exclude = append(set.Exclude, excluded)
		} else {
			set.Include = append(set.Include, commit)
		}
	}
	return set, nil
}

// LocalPatchOptions name a patch in the local repository holding Directory: From to To, or From to
// the worktree when To is empty. Untracked adds the worktree's untracked, unignored files as new
// files.
type LocalPatchOptions struct {
	Directory string
	From      string
	To        string
	Untracked bool
}

// LocalPatch is the patch as git diff --full-index prints it, without renames, external diff drivers
// or textconv, so every side names the blob it holds. It runs with the user's Git configuration, as
// the worktree's files were written with it. With Untracked, the diff runs against a temporary copy of
// the index marking every untracked file intent-to-add, so the checkout's own index is never written.
func LocalPatch(ctx context.Context, options LocalPatchOptions) (patch []byte, err error) {
	env := localEnv(nil)
	if options.Untracked {
		if options.To != "" {
			return nil, fmt.Errorf("%w: untracked files belong to a patch to the worktree", ErrInvalidSource)
		}
		scratch, err := os.MkdirTemp("", "git-patch-index-")
		if err != nil {
			return nil, fmt.Errorf("create a temporary index: %w", err)
		}
		defer func() { err = errors.Join(err, os.RemoveAll(scratch)) }()
		index := filepath.Join(scratch, "index")
		if err := markUntracked(ctx, options.Directory, index); err != nil {
			return nil, err
		}
		env = localEnv([]string{"GIT_INDEX_FILE=" + index})
	}
	args := []string{"diff", "--no-color", "--full-index", "--no-renames", "--no-ext-diff", "--no-textconv", "--end-of-options", options.From}
	if options.To != "" {
		args = append(args, options.To)
	}
	return runBytes(ctx, command{dir: options.Directory, env: env, args: append(args, "--")})
}

// markUntracked writes index as a copy of the checkout's index with its untracked, unignored files
// added intent-to-add.
func markUntracked(ctx context.Context, directory, index string) error {
	current, err := run(ctx, command{dir: directory, args: []string{"rev-parse", "--path-format=absolute", "--git-path", "index"}})
	if err != nil {
		return err
	}
	content, err := os.ReadFile(current)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return fmt.Errorf("read the index of %s: %w", directory, err)
	default:
		if err := os.WriteFile(index, content, 0o600); err != nil {
			return fmt.Errorf("copy the index of %s: %w", directory, err)
		}
	}
	env := localEnv([]string{"GIT_INDEX_FILE=" + index})
	untracked, err := runBytes(ctx, command{dir: directory, env: env, args: []string{"ls-files", "-z", "--others", "--exclude-standard"}})
	if err == nil && len(untracked) > 0 {
		_, err = run(ctx, command{dir: directory, env: env, stdin: untracked, args: []string{"add", "--intent-to-add", "--pathspec-from-file=-", "--pathspec-file-nul"}})
	}
	if err != nil {
		return fmt.Errorf("mark the untracked files of %s intent-to-add: %w", directory, err)
	}
	return nil
}

// LocalCheckoutFileOptions name a file of Commit by Path, relative to Directory, a directory of the
// local repository's worktree.
type LocalCheckoutFileOptions struct {
	Directory string
	Commit    string
	Path      string
}

// ReadLocalCheckoutFile reads the file as a checkout of Commit writes it: the blob after the
// worktree's attributes and filters (eol, ident, LFS) apply. It runs with the user's Git
// configuration, where filters such as LFS are installed.
func ReadLocalCheckoutFile(ctx context.Context, options LocalCheckoutFileOptions) ([]byte, error) {
	return runBytes(ctx, command{dir: options.Directory, env: localEnv(nil), args: []string{"cat-file", "--filters", options.Commit + ":./" + options.Path}})
}

// LocalFetchOptions name refspecs to fetch from Remote into the local repository holding Directory.
type LocalFetchOptions struct {
	Directory string
	Remote    string
	Refspecs  []string
}

// FetchLocal fetches the refspecs without tags, with the user's Git configuration and credentials.
func FetchLocal(ctx context.Context, options LocalFetchOptions) error {
	_, err := run(ctx, command{dir: options.Directory, env: localEnv([]string{"GIT_TERMINAL_PROMPT=0"}),
		args: append([]string{"fetch", "--no-tags", "--end-of-options", options.Remote}, options.Refspecs...)})
	return err
}

// LocalRemoteRefsOptions name the refs, by pattern, Remote of the local repository holding Directory
// advertises.
type LocalRemoteRefsOptions struct {
	Directory string
	Remote    string
	Patterns  []string
}

// ListLocalRemoteRefs lists the refs the remote advertises that match a pattern, with the user's Git
// configuration and credentials. A remote the repository does not configure fails with
// ErrRemoteNotConfigured.
func ListLocalRemoteRefs(ctx context.Context, options LocalRemoteRefsOptions) ([]Ref, error) {
	url, err := run(ctx, command{dir: options.Directory, args: []string{"config", "--default", "", "--get", "remote." + options.Remote + ".url"}})
	if err != nil {
		return nil, err
	}
	if url == "" {
		return nil, fmt.Errorf("%w: %s", ErrRemoteNotConfigured, options.Remote)
	}
	out, err := run(ctx, command{dir: options.Directory, env: localEnv([]string{"GIT_TERMINAL_PROMPT=0"}),
		args: append([]string{"ls-remote", "--refs", "--end-of-options", options.Remote}, options.Patterns...)})
	if err != nil {
		return nil, err
	}
	refs := []Ref{}
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		sha, name, found := strings.Cut(line, "\t")
		if !found {
			return nil, fmt.Errorf("invalid remote ref %q", line)
		}
		ref := Ref{Name: name, FullName: name, SHA: sha}
		if branch, found := strings.CutPrefix(name, "refs/heads/"); found {
			ref.Name, ref.Kind = branch, RefBranch
		} else if tag, found := strings.CutPrefix(name, "refs/tags/"); found {
			ref.Name, ref.Kind = tag, RefTag
		}
		refs = append(refs, ref)
	}
	return refs, nil
}
