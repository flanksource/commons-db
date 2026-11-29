package git

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// ErrAmbiguousObject is an abbreviated object ID that names more than one object.
var ErrAmbiguousObject = errors.New("ambiguous abbreviated object ID")

// LocalBlobsOptions names blobs, by full or abbreviated ID, of the local repository holding Directory.
type LocalBlobsOptions struct {
	Directory string
	IDs       []string
}

// LocalBlob is one blob ReadLocalBlobs asked for: its content, or Missing when the repository lacks it.
type LocalBlob struct {
	Missing bool
	Content []byte
}

// ReadLocalBlobs reads every requested blob, in order, through one git cat-file process. An
// abbreviation that names several objects fails with ErrAmbiguousObject, and an ID naming anything
// but a blob fails.
func ReadLocalBlobs(ctx context.Context, options LocalBlobsOptions) ([]LocalBlob, error) {
	blobs := make([]LocalBlob, len(options.IDs))
	err := readObjectBatch(ctx, objectBatchOptions{Dir: options.Directory, Objects: options.IDs, Read: func(index int, blob batchBlob, content io.Reader) error {
		if blob.Missing {
			blobs[index].Missing = true
			return nil
		}
		read, err := io.ReadAll(content)
		blobs[index].Content = read
		return err
	}})
	if err != nil {
		return nil, fmt.Errorf("read blobs of %q: %w", options.Directory, err)
	}
	return blobs, nil
}

// LocalFilesHashOptions names worktree files of the checkout at Directory, relative to it.
type LocalFilesHashOptions struct {
	Directory string
	Paths     []string
}

// HashLocalFiles returns the blob ID git would store for each worktree file, in order, from one git
// hash-object process. It runs with the user's Git configuration, as git in their shell would, so a
// file hashes to the ID a patch or index they produced holds for it.
func HashLocalFiles(ctx context.Context, options LocalFilesHashOptions) ([]string, error) {
	if len(options.Paths) == 0 {
		return nil, nil
	}
	for _, path := range options.Paths {
		if strings.ContainsAny(path, "\n\r") {
			return nil, fmt.Errorf("worktree file %q cannot be hashed: its path holds a line break", path)
		}
	}
	output, err := run(ctx, command{dir: options.Directory, env: userEnv(), stdin: []byte(strings.Join(options.Paths, "\n") + "\n"), args: []string{"hash-object", "--stdin-paths"}})
	if err != nil {
		return nil, err
	}
	hashes := strings.Fields(output)
	if len(hashes) != len(options.Paths) {
		return nil, fmt.Errorf("git hash-object answered %d hashes for %d files", len(hashes), len(options.Paths))
	}
	return hashes, nil
}

// LocalWorktreeTreeOptions names the checkout whose working tree is hashed, and Keep, the
// slash-separated paths relative to its top level that keep their HEAD entry.
type LocalWorktreeTreeOptions struct {
	Directory string
	Keep      []string
}

// LocalWorktreeTrees are the Git trees of a checkout: Head, its HEAD commit's, and Worktree, its working
// tree's.
type LocalWorktreeTrees struct {
	Head     string
	Worktree string
}

// LocalWorktreeTree hashes the checkout's working tree: HEAD with every tracked change and every
// untracked, unignored file added, and each Keep path restored to HEAD, beside HEAD's own tree. It writes a
// temporary index, so the checkout's own index and working tree are untouched, and it runs with the
// user's Git configuration, as git add in their shell would, so it equals the tree a producer that
// hashed the checkout the same way computed.
func LocalWorktreeTree(ctx context.Context, options LocalWorktreeTreeOptions) (trees LocalWorktreeTrees, err error) {
	root, err := repositoryRoot(ctx, options.Directory)
	if err != nil {
		return LocalWorktreeTrees{}, err
	}
	scratch, err := os.MkdirTemp("", "git-worktree-tree-")
	if err != nil {
		return LocalWorktreeTrees{}, fmt.Errorf("create a temporary index: %w", err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(scratch)) }()
	env := append(userEnv(), "GIT_INDEX_FILE="+filepath.Join(scratch, "index"))
	git := func(args ...string) (string, error) {
		output, err := run(ctx, command{dir: root, env: env, args: args})
		if err != nil {
			return "", fmt.Errorf("the working tree of %s: %w", root, err)
		}
		return output, nil
	}
	if _, err := git("read-tree", "HEAD"); err != nil {
		return LocalWorktreeTrees{}, err
	}
	if trees.Head, err = git("write-tree"); err != nil {
		return LocalWorktreeTrees{}, err
	}
	if _, err := git("add", "-A", "--", "."); err != nil {
		return LocalWorktreeTrees{}, err
	}
	if len(options.Keep) > 0 {
		if _, err := git(append([]string{"reset", "-q", "HEAD", "--"}, options.Keep...)...); err != nil {
			return LocalWorktreeTrees{}, err
		}
	}
	trees.Worktree, err = git("write-tree")
	return trees, err
}

// LocalWorktreeOptions names a detached worktree at Path of the local repository at Repository, and
// the Commit it is added at.
type LocalWorktreeOptions struct {
	Repository string
	Path       string
	Commit     string
}

// AddLocalWorktree adds a detached worktree of Commit at Path.
func AddLocalWorktree(ctx context.Context, options LocalWorktreeOptions) error {
	_, err := run(ctx, command{dir: options.Repository, args: []string{"worktree", "add", "--detach", "--end-of-options", options.Path, options.Commit}})
	return err
}

// RemoveLocalWorktree removes the worktree at Path, with any change in it, when the repository has
// it registered; a path it does not have is left alone.
func RemoveLocalWorktree(ctx context.Context, options LocalWorktreeOptions) error {
	listed, err := run(ctx, command{dir: options.Repository, args: []string{"worktree", "list", "--porcelain", "-z"}})
	if err != nil {
		return err
	}
	for _, field := range strings.Split(listed, "\x00") {
		if field == "worktree "+options.Path {
			_, err := run(ctx, command{dir: options.Repository, args: []string{"worktree", "remove", "--force", "--force", "--", options.Path}})
			return err
		}
	}
	return nil
}

// userEnv is the process environment, the user's Git configuration included, minus the variables
// that steer git to another repository, with prompts disabled and messages in a stable locale.
func userEnv() []string {
	steering := []string{"GIT_DIR=", "GIT_WORK_TREE=", "GIT_INDEX_FILE=", "GIT_OBJECT_DIRECTORY=", "GIT_ALTERNATE_OBJECT_DIRECTORIES=", "GIT_COMMON_DIR=", "GIT_NAMESPACE=", "GIT_PREFIX=", "GIT_TERMINAL_PROMPT=", "LC_ALL="}
	env := []string{"GIT_TERMINAL_PROMPT=0", "LC_ALL=C"}
	for _, entry := range os.Environ() {
		if !slices.ContainsFunc(steering, func(prefix string) bool { return strings.HasPrefix(entry, prefix) }) {
			env = append(env, entry)
		}
	}
	return env
}
