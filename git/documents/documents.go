// Package documents edits one folder of a repository on its own branch: read
// it at a commit, save on the commit that was read, and merge an edit made on
// an older commit. Nothing outside the folder can be written.
package documents

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/flanksource/commons-db/git"
)

// ErrOutsideFolder refuses a path that is not a file path within the folder.
var ErrOutsideFolder = errors.New("path is outside the branch's folder")

// ConflictError names the files, relative to the folder, whose edits conflict.
type ConflictError struct{ Paths []string }

func (e *ConflictError) Error() string {
	return "the branch changed since in " + strings.Join(e.Paths, ", ")
}

// Branch is Folder on the branch Name. Folder "." is the whole repository.
type Branch struct {
	Cache      *git.Cache
	Repository *git.Repository
	Name       string
	Folder     string
}

// Change edits files, whose paths are relative to the folder, as they were at
// the commit Expected.
type Change struct {
	Expected string
	Message  string
	Author   git.Signature
	Files    []git.FileChange
}

// Snapshot is the folder at commit SHA. Close it after reading Files.
type Snapshot struct {
	SHA   string
	Files fs.FS
	tree  *git.Tree
}

func (s *Snapshot) Close() error { return s.tree.Close() }

// mergeAttempts bounds how often Merge starts over because the branch moved
// between reading and pushing.
const mergeAttempts = 5

func (b Branch) validate() error {
	if b.Cache == nil || b.Repository == nil || b.Name == "" {
		return errors.New("document branch: a cache, a repository and a branch name are required")
	}
	if !fs.ValidPath(b.Folder) || strings.Contains(b.Folder, `\`) {
		return fmt.Errorf("document branch %s: folder %q must be a path within the repository", b.Name, b.Folder)
	}
	return nil
}

func (b Branch) ref() string { return "refs/heads/" + b.Name }

// Open reads the folder at the full commit SHA, or at the branch's head when
// sha is empty.
func (b Branch) Open(ctx context.Context, sha string) (*Snapshot, error) {
	if err := b.validate(); err != nil {
		return nil, err
	}
	revision := sha
	if revision == "" {
		head, err := b.head(ctx)
		if err != nil {
			return nil, err
		}
		revision = head
	}
	tree, err := b.Cache.OpenTree(ctx, git.TreeOptions{Repository: b.Repository, Revision: revision})
	if err != nil {
		return nil, err
	}
	files, err := fs.Sub(tree, b.Folder)
	if err != nil {
		return nil, errors.Join(err, tree.Close())
	}
	return &Snapshot{SHA: tree.Info().SHA, Files: files, tree: tree}, nil
}

func (b Branch) head(ctx context.Context) (string, error) {
	refs, err := b.Repository.LsRemote(git.WithFreshRefs(ctx))
	if err != nil {
		return "", err
	}
	ref, err := refs.Resolve(b.ref())
	return ref.SHA, err
}

// Create cuts the branch from base, a branch, tag or commit, with change as
// its first commit and returns that commit. Expected, when set, is the commit
// base must be at. An existing branch is git.ErrBranchExists.
func (b Branch) Create(ctx context.Context, base string, change Change) (string, error) {
	request, err := b.request(change)
	if err != nil {
		return "", err
	}
	request.Base = base
	result, err := b.Cache.Apply(ctx, b.Repository, request)
	return result.CommitSHA, err
}

// Save commits change on the branch and returns the commit. A branch that is
// no longer at Expected is git.ErrBaseMoved.
func (b Branch) Save(ctx context.Context, change Change) (string, error) {
	request, err := b.request(change)
	if err != nil {
		return "", err
	}
	request.Base, request.UpdateExisting = b.ref(), true
	result, err := b.Cache.Apply(ctx, b.Repository, request)
	return result.CommitSHA, err
}

// Merge commits change like Save, first merging it with what the branch
// gained since Expected. Edits to the same lines are a *ConflictError, which
// errors.As finds. It
// returns the branch's head unchanged when that already holds the change.
// Each merge records the change in its commit, so a caller unsure whether one
// was pushed can repeat it: the same change returns the commit that applied
// it, whatever the branch gained after, even when it was reverted.
func (b Branch) Merge(ctx context.Context, change Change) (string, error) {
	if _, err := b.request(change); err != nil {
		return "", err
	}
	if !fullSHA.MatchString(change.Expected) {
		return "", fmt.Errorf("merge into %s: give the full commit the edit was made on, got %q", b.Name, change.Expected)
	}
	identity, err := change.identity()
	if err != nil {
		return "", err
	}
	for attempt := 1; ; attempt++ {
		merged, applied, err := b.merge(ctx, change, identity)
		if err != nil || applied != "" {
			return applied, err
		}
		if len(merged.Files) == 0 {
			return merged.Expected, nil
		}
		merged.Message = withTrailer(change.Message, changeTrailer+identity)
		sha, err := b.Save(ctx, merged)
		if !errors.Is(err, git.ErrBaseMoved) || attempt == mergeAttempts {
			return sha, err
		}
	}
}

const changeTrailer = "Document-Change: "

var (
	fullSHA     = regexp.MustCompile(`^[0-9a-f]{40}$`)
	trailerLine = regexp.MustCompile(`^[A-Za-z0-9-]+: \S`)
)

// identity is the same for a repeated change and different for any other.
func (c Change) identity() (string, error) {
	encoded, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

// withTrailer adds trailer to the message's last block of trailers, if any.
func withTrailer(message, trailer string) string {
	message = strings.TrimSpace(message)
	lines := strings.Split(message, "\n")
	if len(lines) > 1 && trailerLine.MatchString(lines[len(lines)-1]) {
		return message + "\n" + trailer
	}
	return message + "\n\n" + trailer
}

// applied is the commit between base and head that merged the change, or "".
func (b Branch) applied(ctx context.Context, base, head, identity string) (string, error) {
	if base == head {
		return "", nil
	}
	commits, err := b.Cache.Log(ctx, b.Repository, git.LogOptions{Base: base, Head: head})
	if err != nil {
		return "", err
	}
	for _, commit := range commits {
		if slices.Contains(strings.Split(commit.Body, "\n"), changeTrailer+identity) {
			return commit.SHA, nil
		}
	}
	return "", nil
}

// merge is change as an edit of the branch's head, without the files the head
// already has as change leaves them, or the commit that already applied it.
func (b Branch) merge(ctx context.Context, change Change, identity string) (_ Change, applied string, err error) {
	head, err := b.Open(ctx, "")
	if err != nil {
		return Change{}, "", err
	}
	defer func() { err = errors.Join(err, head.Close()) }()
	if applied, err := b.applied(ctx, change.Expected, head.SHA, identity); err != nil || applied != "" {
		return Change{}, applied, err
	}
	base, err := b.Open(ctx, change.Expected)
	if err != nil {
		return Change{}, "", err
	}
	defer func() { err = errors.Join(err, base.Close()) }()

	merged, conflict := change, &ConflictError{}
	merged.Expected, merged.Files = head.SHA, nil
	for _, file := range change.Files {
		result, changed, err := mergeFile(ctx, base.Files, head.Files, file)
		switch {
		case errors.Is(err, git.ErrMergeConflict):
			conflict.Paths = append(conflict.Paths, file.Path)
		case err != nil:
			return Change{}, "", fmt.Errorf("merge %s: %w", file.Path, err)
		case changed:
			merged.Files = append(merged.Files, result)
		}
	}
	if len(conflict.Paths) > 0 {
		return Change{}, "", conflict
	}
	return merged, "", nil
}

// version is a file's content at a commit, or its absence.
type version struct {
	content []byte
	present bool
}

func (v version) equal(other version) bool {
	return v.present == other.present && bytes.Equal(v.content, other.content)
}

func readVersion(files fs.FS, name string) (version, error) {
	content, err := fs.ReadFile(files, name)
	if errors.Is(err, fs.ErrNotExist) {
		return version{}, nil
	}
	return version{content: content, present: err == nil}, err
}

func mergeFile(ctx context.Context, base, head fs.FS, file git.FileChange) (_ git.FileChange, changed bool, err error) {
	before, err := readVersion(base, file.Path)
	if err != nil {
		return file, false, err
	}
	ours, err := readVersion(head, file.Path)
	if err != nil {
		return file, false, err
	}
	theirs := version{content: file.Content, present: true}
	if file.Delete {
		theirs = version{}
	}
	switch {
	case ours.equal(theirs), theirs.equal(before):
		return file, false, nil
	case ours.equal(before):
		return file, true, nil
	case !before.present || !ours.present || !theirs.present:
		return file, false, git.ErrMergeConflict
	}
	content, err := git.MergeFile(ctx, git.FileVersions{Base: before.content, Ours: ours.content, Theirs: theirs.content})
	return git.FileChange{Path: file.Path, Content: content}, !bytes.Equal(content, ours.content), err
}

// request is change with its paths moved into the folder.
func (b Branch) request(change Change) (git.ChangeRequest, error) {
	if err := b.validate(); err != nil {
		return git.ChangeRequest{}, err
	}
	files := make([]git.FileChange, len(change.Files))
	seen := map[string]bool{}
	for i, file := range change.Files {
		if !fs.ValidPath(file.Path) || file.Path == "." || strings.Contains(file.Path, `\`) {
			return git.ChangeRequest{}, fmt.Errorf("%w: %q", ErrOutsideFolder, file.Path)
		}
		if seen[file.Path] {
			return git.ChangeRequest{}, fmt.Errorf("document change edits %s more than once", file.Path)
		}
		seen[file.Path] = true
		files[i] = file
		files[i].Path = path.Join(b.Folder, file.Path)
	}
	return git.ChangeRequest{Branch: b.Name, BaseSHA: change.Expected, Message: change.Message, Author: change.Author, Files: files}, nil
}
