package git

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// applyInIndex commits request.Files onto base without a worktree, in the
// mirror under the shared lock: a scratch index read from base takes the files
// through update-index from a scratch directory holding only them (so the
// base's .gitattributes still apply and an existing file keeps its mode), then
// write-tree, commit-tree and a push of that commit.
func (c *Cache) applyInIndex(ctx context.Context, repo *Repository, base Ref, request ChangeRequest) (ChangeResult, error) {
	var result ChangeResult
	err := c.withRefs(ctx, repo, refReadOptions{Refs: []refOn{{repo, base.SHA}}}, func(mirror string, _ []string) error {
		sha, err := commitInIndex(ctx, indexTarget{Directory: mirror, Scratch: filepath.Dir(mirror)}, base.SHA, request)
		if err != nil {
			return err
		}
		result, err = publishCommit(ctx, mirror, repo, sha, request)
		return err
	})
	return result, err
}

// indexScratch is a temporary index over the mirror with a work tree holding
// only the changed files.
type indexScratch struct {
	mirror, index, tree string
	trustFileMode       bool
}

func (s indexScratch) run(ctx context.Context, stdin []byte, args ...string) (string, error) {
	env := append(baseEnv(configPair{"core.fileMode", strconv.FormatBool(s.trustFileMode)}, configPair{"core.ignoreCase", "false"}), "GIT_INDEX_FILE="+s.index)
	prefix := []string{"--git-dir=" + s.mirror, "--work-tree=" + s.tree, "--literal-pathspecs"}
	return run(ctx, command{dir: s.tree, env: env, stdin: stdin, args: append(prefix, args...)})
}

// indexTarget is the repository a commit is written to, and an existing
// directory outside any work tree to create its scratch index in.
type indexTarget struct{ Directory, Scratch string }

// commitInIndex writes the commit of request.Files on base and returns its
// SHA, refusing a change that leaves base's tree as it was.
func commitInIndex(ctx context.Context, target indexTarget, base string, request ChangeRequest) (sha string, err error) {
	mirror := target.Directory
	if strings.TrimSpace(request.Message) == "" {
		return "", errors.New("commit message is required")
	}
	identity, err := request.Author.env()
	if err != nil {
		return "", err
	}
	scratch, err := os.MkdirTemp(target.Scratch, "index-")
	if err != nil {
		return "", fmt.Errorf("create scratch index: %w", err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(scratch)) }()
	index := indexScratch{mirror: mirror, index: filepath.Join(scratch, "index"), tree: filepath.Join(scratch, "tree")}
	if err := os.Mkdir(index.tree, 0o755); err != nil {
		return "", fmt.Errorf("create scratch work tree: %w", err)
	}
	read := []string{"read-tree", "--empty"}
	if base != "" {
		read = []string{"read-tree", "--end-of-options", base}
	}
	if _, err := index.run(ctx, nil, read...); err != nil {
		return "", err
	}
	if err := index.stage(ctx, request.Files); err != nil {
		return "", err
	}
	tree, err := index.run(ctx, nil, "write-tree")
	if err != nil {
		return "", err
	}
	if base == "" {
		return run(ctx, command{dir: mirror, env: append(baseEnv(), identity...), stdin: []byte(cleanupWhitespace(request.Message)),
			args: []string{"commit-tree", "-F", "-", "--end-of-options", tree}})
	}
	baseTree, err := run(ctx, command{dir: mirror, args: []string{"rev-parse", "--verify", "--end-of-options", base + "^{tree}"}})
	if err != nil {
		return "", err
	}
	if tree == baseTree {
		return "", fmt.Errorf("change %s has nothing to commit: its files are already on %s", request.Branch, request.Base)
	}
	return run(ctx, command{dir: mirror, env: append(baseEnv(), identity...), stdin: []byte(cleanupWhitespace(request.Message)),
		args: []string{"commit-tree", "-p", base, "-F", "-", "--end-of-options", tree}})
}

// stage applies files in order to the scratch work tree, then updates the
// index with every touched path: an absent file is removed, then a present one
// added. Deleting a file neither written earlier nor in the base fails.
//
// A removal names its index entry and touches the work tree only for a file
// written here: on a disk that ignores case, a path the base holds in another
// case is the file just written.
func (s indexScratch) stage(ctx context.Context, files []FileChange) error {
	var paths, inBase []string
	present := map[string]bool{}
	for _, file := range files {
		clean, err := cleanChangePath(file.Path)
		if err != nil {
			return err
		}
		path, target := filepath.ToSlash(clean), filepath.Join(s.tree, clean)
		if !slices.Contains(paths, path) {
			paths = append(paths, path)
		}
		wasPresent, seen := present[path]
		present[path] = !file.Delete
		if !file.Delete {
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return fmt.Errorf("create directory for %s: %w", file.Path, err)
			}
			if err := os.WriteFile(target, file.Content, 0o644); err != nil {
				return fmt.Errorf("write %s: %w", file.Path, err)
			}
			continue
		}
		if seen && !wasPresent {
			return fmt.Errorf("delete %s: it was already deleted", file.Path)
		}
		if !seen {
			inBase = append(inBase, path)
			continue
		}
		if err := os.Remove(target); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("delete %s: %w", file.Path, err)
		}
	}
	if err := s.requireEntries(ctx, inBase); err != nil {
		return err
	}
	removed, added := []string{}, []string{}
	for _, path := range paths {
		if present[path] {
			added = append(added, path)
		} else {
			removed = append(removed, path)
		}
	}
	if err := s.updateIndex(ctx, "--force-remove", removed); err != nil {
		return err
	}
	return s.updateIndex(ctx, "--add", added)
}

func (s indexScratch) updateIndex(ctx context.Context, mode string, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	_, err := s.run(ctx, []byte(strings.Join(paths, "\x00")+"\x00"), "update-index", mode, "-z", "--stdin")
	return err
}

// requireEntries fails unless every path is a file of the index.
func (s indexScratch) requireEntries(ctx context.Context, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	// The whole index is listed because naming the paths can exceed the
	// length of a command line, and ls-files reads none from stdin.
	listed, err := s.run(ctx, nil, "ls-files", "-z", "--cached")
	if err != nil {
		return err
	}
	entries := map[string]bool{}
	for entry := range strings.SplitSeq(listed, "\x00") {
		entries[entry] = true
	}
	for _, path := range paths {
		if !entries[path] {
			return fmt.Errorf("delete %s: no such file", path)
		}
	}
	return nil
}

// publishCommit pushes sha as request.Branch, with request.Tag created on it
// in the mirror for the push and deleted afterwards.
func publishCommit(ctx context.Context, mirror string, repo *Repository, sha string, request ChangeRequest) (result ChangeResult, err error) {
	options := PushOptions{Branch: request.Branch, Commit: sha, createOnly: !request.UpdateExisting}
	if request.UpdateExisting {
		protected, err := repo.BranchProtected(ctx, request.Branch)
		if err != nil {
			return ChangeResult{}, fmt.Errorf("verify protection of %s before pushing: %w", request.Branch, err)
		}
		if protected {
			return ChangeResult{}, fmt.Errorf("%w: %s", ErrBranchProtected, request.Branch)
		}
		// The commit was built with the reviewed SHA as its only parent.
		options.Force, options.ExpectedSHA = true, request.BaseSHA
	}
	result = ChangeResult{Branch: request.Branch, CommitSHA: sha}
	if request.Tag != nil {
		tag := *request.Tag
		tag.Tagger = request.Author
		stored := tag.Name
		if _, shared := repo.Provider.(RemoteHistoryProvider); shared {
			unique, err := worktreeName(Ref{FullName: sha}, true)
			if err != nil {
				return ChangeResult{}, err
			}
			stored = "commons-cache/" + repo.URL.CacheKey() + "/" + unique + "/" + tag.Name
		}
		if err := writeNamedTag(ctx, namedTagOptions{Directory: mirror, Commit: sha, Name: stored, Tag: tag}); err != nil {
			return ChangeResult{}, err
		}
		defer func() {
			_, deleted := run(ctx, command{dir: mirror, args: []string{"tag", "--delete", "--end-of-options", stored}})
			err = errors.Join(err, deleted)
		}()
		options.Tags, result.Tag = []string{tag.Name}, tag.Name
		options.tagRefs = map[string]string{tag.Name: stored}
	}
	if err := push(ctx, mirror, repo, options); err != nil {
		if request.UpdateExisting {
			refs, readErr := repo.LsRemote(WithFreshRefs(ctx))
			if readErr == nil {
				ref, exists := refs.findIn(refs.Branches, request.Branch)
				switch {
				case !exists:
					return ChangeResult{}, baseMoved(request, "absent")
				case ref.SHA != request.BaseSHA:
					return ChangeResult{}, baseMoved(request, ref.SHA)
				}
			}
			return ChangeResult{}, errors.Join(err, readErr)
		}
		return ChangeResult{}, err
	}
	return result, nil
}

// cleanupWhitespace is git commit's whitespace cleanup of a message: trailing
// whitespace stripped from each line, leading and trailing blank lines dropped,
// runs of blank lines collapsed to one, ending in a newline.
func cleanupWhitespace(message string) string {
	var kept []string
	for _, line := range strings.Split(message, "\n") {
		line = strings.TrimRight(line, " \t\r\v\f")
		if line == "" && (len(kept) == 0 || kept[len(kept)-1] == "") {
			continue
		}
		kept = append(kept, line)
	}
	for len(kept) > 0 && kept[len(kept)-1] == "" {
		kept = kept[:len(kept)-1]
	}
	return strings.Join(kept, "\n") + "\n"
}
