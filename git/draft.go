package git

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// draftRefPrefix holds, per repository a mirror serves, the local branches
// drafts commit to. They are the only refs of a mirror a fetch cannot restore.
const draftRefPrefix = "refs/commons-cache/drafts/"

var (
	// ErrDraftMoved is returned when a draft is not at the commit the caller read.
	ErrDraftMoved = errors.New("draft branch moved")
	// ErrDraftDiverged is returned when the remote branch holds commits the draft lacks.
	ErrDraftDiverged = errors.New("draft branch and its remote branch have diverged")
	// ErrBranchCheckedOut is returned when a worktree has the branch checked out:
	// moving it would leave that worktree's files and index behind its HEAD.
	ErrBranchCheckedOut = errors.New("branch is checked out")
)

// Draft is a branch committed to without a worktree and pushed on demand. It
// lives in the local repository holding Directory as an ordinary branch, or,
// without a Directory, in Repository's cache mirror. Repository is where Push
// and Squash publish it; a local draft may have none.
type Draft struct {
	Cache      *Cache
	Directory  string
	Repository *Repository
	Branch     string
}

// DraftCommit commits Files on the draft, which must be at Expected.
type DraftCommit struct {
	Expected string
	Files    []FileChange
	Message  string
	Author   Signature
}

// DraftSquash replaces the draft's commits since its merge base with Base by
// one commit of the same tree. The draft must be at Expected.
type DraftSquash struct {
	Base     Ref
	Expected string
	Message  string
	Author   Signature
}

// DraftState compares a draft with the base it was cut from and with its
// remote branch. Remote is empty until the branch is pushed. Behind means the
// remote only has newer commits, which FastForward takes. CheckedOut is the
// worktree that has the branch checked out, which keeps Commit from moving it.
type DraftState struct {
	Head            string
	MergeBase       string
	Remote          string
	Ahead           int
	Unpushed        int
	Behind          bool
	Diverged        bool
	CheckedOut      string
	Changes         []Change
	UnpushedChanges []Change
}

func (d Draft) ref() string {
	if d.Directory != "" {
		return "refs/heads/" + d.Branch
	}
	return draftRefPrefix + d.Repository.URL.CacheKey() + "/" + d.Branch
}

// within runs fn in the repository holding the draft: the local repository's
// common directory, or the mirror under its exclusive lock.
func (d Draft) within(ctx context.Context, fn func(ctx context.Context, dir string, mirror *mirrorPaths) error) (err error) {
	if err := ValidateBranchName(d.Branch); err != nil {
		return err
	}
	if d.Directory != "" {
		dir, err := run(ctx, command{dir: d.Directory, args: []string{"rev-parse", "--path-format=absolute", "--git-common-dir"}})
		if err != nil {
			return fmt.Errorf("%w: %s: %w", ErrNotRepository, d.Directory, err)
		}
		return fn(ctx, dir, nil)
	}
	if d.Cache == nil || d.Repository == nil {
		return fmt.Errorf("%w: a draft needs a local directory, or a cache and repository", ErrInvalidSource)
	}
	mirror, err := d.Cache.mirrorPaths(d.Repository)
	if err != nil {
		return err
	}
	ctx, unlock, err := mirror.lockWrite(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, unlock()) }()
	if err := mirror.ensure(ctx, d.Repository); err != nil {
		return err
	}
	return fn(ctx, mirror.git, &mirror)
}

func (d Draft) head(ctx context.Context, dir string) (string, error) {
	sha, err := run(ctx, command{dir: dir, args: []string{"rev-parse", "--verify", "--quiet", "--end-of-options", d.ref() + "^{commit}"}})
	if exitCode(err) == 1 {
		return "", fmt.Errorf("%w: draft %s", ErrRevisionNotFound, d.Branch)
	}
	return sha, err
}

func (d Draft) expect(ctx context.Context, dir, expected string) error {
	head, err := d.head(ctx, dir)
	if err != nil {
		return err
	}
	if head != expected {
		return fmt.Errorf("%w: %s is at %s, expected %s", ErrDraftMoved, d.Branch, head, expected)
	}
	return nil
}

// move points the draft at next, from the commit previous (empty creates it).
// The caller has already checked what it can; git's own compare-and-swap
// decides between concurrent writers.
func (d Draft) move(ctx context.Context, dir string, mirror *mirrorPaths, next, previous string) error {
	if mirror != nil {
		if err := mirror.retain(ctx, []string{next}, false); err != nil {
			return err
		}
	}
	if previous == "" {
		previous = strings.Repeat("0", len(next))
	}
	if _, err := run(ctx, command{dir: dir, args: []string{"update-ref", d.ref(), next, previous}}); err != nil {
		if current, headErr := d.head(ctx, dir); headErr == nil && current != previous {
			return fmt.Errorf("%w: %s is at %s: %w", ErrDraftMoved, d.Branch, current, err)
		}
		return fmt.Errorf("move draft %s: %w", d.Branch, err)
	}
	return nil
}

func (d Draft) checkedOut(ctx context.Context, dir string) (string, error) {
	if d.Directory == "" {
		return "", nil
	}
	worktrees, err := listWorktrees(ctx, dir)
	if err != nil {
		return "", err
	}
	for _, worktree := range worktrees {
		if worktree.Branch == d.ref() {
			return worktree.Path, nil
		}
	}
	return "", nil
}

func (d Draft) refuseCheckedOut(ctx context.Context, dir string) error {
	path, err := d.checkedOut(ctx, dir)
	if err != nil || path == "" {
		return err
	}
	return fmt.Errorf("%w: %s in %s", ErrBranchCheckedOut, d.Branch, path)
}

// obtain makes ref's commit present: fetched into a mirror, but never into a
// local repository, whose owner fetches it.
func (d Draft) obtain(ctx context.Context, dir string, mirror *mirrorPaths, ref Ref) error {
	if mirror != nil {
		return mirror.prepareRef(ctx, prepareOptions{Repo: d.Repository, Ref: ref})
	}
	if !hasCommit(ctx, dir, ref.SHA) {
		return fmt.Errorf("%w: commit %s of %s is not in %s; fetch it there first", ErrRevisionNotFound, ref.SHA, ref.Name, d.Directory)
	}
	return nil
}

// Head is the draft's commit; a draft that does not exist is ErrRevisionNotFound.
func (d Draft) Head(ctx context.Context) (sha string, err error) {
	err = d.within(ctx, func(ctx context.Context, dir string, _ *mirrorPaths) error {
		sha, err = d.head(ctx, dir)
		return err
	})
	return sha, err
}

// ListDrafts lists the drafts of d's repository whose branch name starts with
// prefix. In a local repository those are its branches under prefix.
func (d Draft) ListDrafts(ctx context.Context, prefix string) (drafts []Ref, err error) {
	d.Branch = strings.TrimSuffix(prefix, "/")
	if d.Branch == "" {
		return nil, errors.New("listing drafts needs a branch prefix")
	}
	root := strings.TrimSuffix(d.ref(), d.Branch)
	err = d.within(ctx, func(ctx context.Context, dir string, _ *mirrorPaths) error {
		out, err := run(ctx, command{dir: dir, args: []string{"for-each-ref", "--format=%(objectname) %(refname)", d.ref() + "/"}})
		if err != nil {
			return err
		}
		for _, line := range lines(out) {
			sha, name, _ := strings.Cut(line, " ")
			drafts = append(drafts, Ref{Name: strings.TrimPrefix(name, root), FullName: name, SHA: sha, Kind: RefBranch})
		}
		return nil
	})
	return drafts, err
}

// Create starts the draft at base. An existing draft is ErrBranchExists.
func (d Draft) Create(ctx context.Context, base Ref) error {
	return d.within(ctx, func(ctx context.Context, dir string, mirror *mirrorPaths) error {
		if _, err := d.head(ctx, dir); err == nil {
			return fmt.Errorf("%w: draft %s", ErrBranchExists, d.Branch)
		} else if !errors.Is(err, ErrRevisionNotFound) {
			return err
		}
		if err := d.obtain(ctx, dir, mirror, base); err != nil {
			return err
		}
		return d.move(ctx, dir, mirror, base.SHA, "")
	})
}

// Commit writes one commit on the draft and returns it, touching no worktree,
// index or HEAD.
func (d Draft) Commit(ctx context.Context, commit DraftCommit) (sha string, err error) {
	err = d.within(ctx, func(ctx context.Context, dir string, mirror *mirrorPaths) error {
		if err := d.refuseCheckedOut(ctx, dir); err != nil {
			return err
		}
		if err := d.expect(ctx, dir, commit.Expected); err != nil {
			return err
		}
		if sha, err = commitInIndex(ctx, indexTarget{Directory: dir, Scratch: dir}, commit.Expected, ChangeRequest{
			Base: d.Branch, Branch: d.Branch, Files: commit.Files, Message: commit.Message, Author: commit.Author,
		}); err != nil {
			return err
		}
		return d.move(ctx, dir, mirror, sha, commit.Expected)
	})
	if err != nil {
		return "", err
	}
	return sha, nil
}

func (d Draft) remote(ctx context.Context) (string, error) {
	if d.Repository == nil {
		return "", nil
	}
	refs, err := d.Repository.LsRemote(ctx)
	if err != nil {
		return "", err
	}
	ref, _ := refs.findIn(refs.Branches, d.Branch)
	return ref.SHA, nil
}

// State compares the draft with base.
func (d Draft) State(ctx context.Context, base Ref) (state DraftState, err error) {
	remote, err := d.remote(ctx)
	if err != nil {
		return DraftState{}, err
	}
	err = d.within(ctx, func(ctx context.Context, dir string, mirror *mirrorPaths) error {
		if err := d.obtain(ctx, dir, mirror, base); err != nil {
			return err
		}
		state, err = d.state(ctx, dir, mirror, base.SHA, remote)
		return err
	})
	return state, err
}

func (d Draft) state(ctx context.Context, dir string, mirror *mirrorPaths, base, remote string) (DraftState, error) {
	state := DraftState{Remote: remote}
	var err error
	if state.Head, err = d.head(ctx, dir); err != nil {
		return state, err
	}
	if state.CheckedOut, err = d.checkedOut(ctx, dir); err != nil {
		return state, err
	}
	if state.MergeBase, err = mergeBase(ctx, dir, base, state.Head); err != nil {
		return state, err
	}
	pushed := state.MergeBase
	if remote != "" {
		if err := d.obtain(ctx, dir, mirror, Ref{Name: d.Branch, SHA: remote, Kind: RefBranch}); errors.Is(err, ErrRevisionNotFound) {
			// A local repository lacks the commit, so its own draft cannot contain it.
			state.Diverged = true
		} else if err != nil {
			return state, err
		} else {
			shared, err := mergeBase(ctx, dir, remote, state.Head)
			if err != nil {
				return state, err
			}
			state.Behind = shared == state.Head && remote != state.Head
			state.Diverged = shared != state.Head && shared != remote
			pushed = shared
		}
	}
	if state.Ahead, err = countCommits(ctx, dir, state.MergeBase, state.Head); err != nil {
		return state, err
	}
	if state.Unpushed, err = countCommits(ctx, dir, pushed, state.Head); err != nil {
		return state, err
	}
	if state.Changes, err = treeChanges(ctx, dir, state.MergeBase, state.Head); err != nil {
		return state, err
	}
	state.UnpushedChanges, err = treeChanges(ctx, dir, pushed, state.Head)
	return state, err
}

func countCommits(ctx context.Context, dir, from, to string) (int, error) {
	out, err := run(ctx, command{dir: dir, args: []string{"rev-list", "--count", "--end-of-options", from + ".." + to}})
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(out)
}

func treeChanges(ctx context.Context, dir, from, to string) ([]Change, error) {
	out, err := runBytes(ctx, command{dir: dir, args: diffTreeArgs([]string{from, to}, ChangesOptions{})})
	if err != nil {
		return nil, err
	}
	return parseChanges(string(out))
}

// FastForward moves a draft that is Behind to its remote branch.
func (d Draft) FastForward(ctx context.Context) error {
	remote, err := d.remote(WithFreshRefs(ctx))
	if err != nil {
		return err
	}
	return d.within(ctx, func(ctx context.Context, dir string, mirror *mirrorPaths) error {
		head, err := d.head(ctx, dir)
		if err != nil {
			return err
		}
		state, err := d.state(ctx, dir, mirror, head, remote)
		if err != nil || !state.Behind {
			return err
		}
		if err := d.refuseCheckedOut(ctx, dir); err != nil {
			return err
		}
		return d.move(ctx, dir, mirror, remote, head)
	})
}

// publishable is the remote branch's current commit, once pushing over it is allowed.
func (d Draft) publishable(ctx context.Context) (string, error) {
	if d.Repository == nil {
		return "", errors.New("the draft has no repository to push to")
	}
	remote, err := d.remote(WithFreshRefs(ctx))
	if err != nil || remote == "" {
		return "", err
	}
	protected, err := d.Repository.BranchProtected(ctx, d.Branch)
	if err != nil {
		return "", fmt.Errorf("verify protection of %s before pushing: %w", d.Branch, err)
	}
	if protected {
		return "", fmt.Errorf("%w: %s", ErrBranchProtected, d.Branch)
	}
	return remote, nil
}

// publish pushes sha as the draft's branch, leased on remote (empty creates it).
func (d Draft) publish(ctx context.Context, dir string, mirror *mirrorPaths, sha, remote string) error {
	options := PushOptions{Branch: d.Branch, Commit: sha, createOnly: remote == ""}
	if remote != "" {
		options.Force, options.ExpectedSHA = true, remote
	}
	if err := push(ctx, dir, d.Repository, options); err != nil {
		return err
	}
	if mirror != nil {
		if err := recordCacheRef(ctx, dir, d.Repository, Ref{Name: d.Branch, SHA: sha, Kind: RefBranch}); err != nil {
			return err
		}
	}
	return d.Repository.InvalidateRefs(ctx)
}

// Push publishes the draft, which must be at expected and contain everything
// its remote branch has.
func (d Draft) Push(ctx context.Context, expected string) error {
	remote, err := d.publishable(ctx)
	if err != nil {
		return err
	}
	return d.within(ctx, func(ctx context.Context, dir string, mirror *mirrorPaths) error {
		if err := d.expect(ctx, dir, expected); err != nil {
			return err
		}
		if err := d.refuseDiverged(ctx, dir, mirror, remote); err != nil {
			return err
		}
		if remote == expected {
			return nil
		}
		return d.publish(ctx, dir, mirror, expected, remote)
	})
}

func (d Draft) refuseDiverged(ctx context.Context, dir string, mirror *mirrorPaths, remote string) error {
	if remote == "" {
		return nil
	}
	head, err := d.head(ctx, dir)
	if err != nil {
		return err
	}
	state, err := d.state(ctx, dir, mirror, head, remote)
	if err != nil {
		return err
	}
	if state.Diverged || state.Behind {
		return fmt.Errorf("%w: %s is at %s on the remote", ErrDraftDiverged, d.Branch, remote)
	}
	return nil
}

// Squash publishes the draft as one commit on its merge base with Base and
// returns that commit. The commit has the draft's own tree, so it cannot
// conflict. The push is leased on the remote commit the draft contains, and
// the draft keeps its commits if the push fails.
func (d Draft) Squash(ctx context.Context, squash DraftSquash) (sha string, err error) {
	remote, err := d.publishable(ctx)
	if err != nil {
		return "", err
	}
	identity, err := squash.Author.env()
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(squash.Message) == "" {
		return "", errors.New("commit message is required")
	}
	err = d.within(ctx, func(ctx context.Context, dir string, mirror *mirrorPaths) error {
		if err := d.refuseCheckedOut(ctx, dir); err != nil {
			return err
		}
		if err := d.expect(ctx, dir, squash.Expected); err != nil {
			return err
		}
		if err := d.refuseDiverged(ctx, dir, mirror, remote); err != nil {
			return err
		}
		if err := d.obtain(ctx, dir, mirror, squash.Base); err != nil {
			return err
		}
		base, err := mergeBase(ctx, dir, squash.Base.SHA, squash.Expected)
		if err != nil {
			return err
		}
		changes, err := treeChanges(ctx, dir, base, squash.Expected)
		if err != nil {
			return err
		}
		if len(changes) == 0 {
			return fmt.Errorf("draft %s has no changes to publish", d.Branch)
		}
		if sha, err = run(ctx, command{dir: dir, env: append(baseEnv(), identity...), stdin: []byte(cleanupWhitespace(squash.Message)),
			args: []string{"commit-tree", "-p", base, "-F", "-", "--end-of-options", squash.Expected + "^{tree}"}}); err != nil {
			return err
		}
		if err := d.publish(ctx, dir, mirror, sha, remote); err != nil {
			return err
		}
		return d.move(ctx, dir, mirror, sha, squash.Expected)
	})
	return sha, err
}

// unpublishedDraft is a draft ref of the mirror whose commits no recorded
// remote branch contains, or "".
func unpublishedDraft(ctx context.Context, mirror, key string) (string, error) {
	drafts, err := run(ctx, command{dir: mirror, args: []string{"for-each-ref", "--format=%(refname) %(objectname)", draftRefPrefix}})
	if err != nil {
		return "", err
	}
	for _, line := range lines(drafts) {
		name, sha, _ := strings.Cut(line, " ")
		published, err := run(ctx, command{dir: mirror, args: []string{"for-each-ref", "--count=1", "--contains=" + sha, "--format=%(refname)", cacheRefPrefix + key + "/heads/"}})
		if err != nil {
			return "", err
		}
		if published == "" {
			return name, nil
		}
	}
	return "", nil
}
