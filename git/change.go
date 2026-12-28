package git

import (
	"context"
	"errors"
	"fmt"
	"regexp"
)

// trailerPattern is one git trailer line: a token key, ": ", a value.
var trailerPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*: [^\r\n]*\S$`)

// FileChange writes Content to Path, or deletes Path when Delete is set.
type FileChange struct {
	Path    string
	Content []byte
	Delete  bool
}

// ChangeRequest commits Files on a new Branch cut from Base, pushes it and,
// optionally, tags the commit and opens a pull request into Base.
//
// BaseSHA, when set, pins the change to the commit the caller verified Files
// against: the branch is cut from exactly that commit, and a Base whose head
// is anywhere else fails with ErrBaseMoved before anything is pushed.
// UpdateExisting requires Base to be the full ref of Branch and BaseSHA to
// be set. The push accepts the new child commit only at that reviewed tip.
//
// CherryPick replays full commit SHAs in order onto the branch (git
// cherry-pick -x, Author as committer, the original author kept) before Files
// are committed; Files may then be empty. A conflict aborts with
// *CherryPickConflictError, a merge commit needs CherryPickMainline (the
// 1-based parent to replay it against), and a commit already on the base is
// *CherryPickEmptyError unless AllowEmpty skips it. Trailers ("Key: value"
// lines) are appended to every replayed commit's message, after its origin
// line; Message is the message of the Files commit only. Nothing is pushed on
// any failure.
//
// Head, instead of CherryPick and Files, points Branch at that full commit
// SHA as is: a pull request of it merges its history into Base. It must share
// history with Base (ErrUnrelatedHistories) and not already be on it.
//
// Source is the repository the CherryPick, Head or Rebase commits are fetched
// from when it is not the changed one, e.g. a fork; nil is the changed
// repository.
//
// Pick is how CherryPick commits land: PickCherryPick (the default) runs git
// cherry-pick -x and needs history shared with Base; PickReplay applies each
// commit's patch as a new commit (git format-patch | git am --3way) keeping
// its message, author and date, and needs no shared history. Squash then
// folds the landed commits into one: their messages joined in order, the
// first commit's author and date, a Co-authored-by trailer per other author,
// then Trailers.
//
// Rebase, instead of CherryPick, Files and Head, rebases the commits of that
// full SHA which Base lacks onto Base with git rebase: linear, each commit's
// message, author and date kept, so it takes no Trailers. It must share
// history with Base (ErrUnrelatedHistories).
//
// PickDiff, instead of any other content, cherry-picks the net change between
// two commits as one commit by Author.
type ChangeRequest struct {
	Base               string
	BaseSHA            string
	Branch             string
	UpdateExisting     bool // Commit Files on the reviewed tip of Base and update that same branch.
	Message            string
	Author             Signature
	Source             *Repository
	Head               string
	Rebase             string
	Pick               PickStrategy
	Squash             bool
	CherryPick         []string
	CherryPickMainline int
	PickDiff           *PickDiff
	// Merge merges each head in order onto the base with a merge commit of
	// its own; it takes no other content.
	Merge       []MergeCommit
	AllowEmpty  bool
	Trailers    []string
	Files       []FileChange
	PullRequest *PullRequestRequest
	Tag         *TagOptions
}

// ChangeResult is what Apply pushed and opened. SkippedCherryPicks are the
// CherryPick commits AllowEmpty skipped as already applied.
type ChangeResult struct {
	Branch             string
	CommitSHA          string
	PullRequest        *PullRequest
	Tag                string
	SkippedCherryPicks []string
}

// Apply runs a ChangeRequest. Every check that can fail without touching the
// remote runs first: a provider without pull requests returns
// ErrPullRequestsUnsupported and an existing remote branch ErrBranchExists,
// before anything is pushed.
func (c *Cache) Apply(ctx context.Context, repo *Repository, request ChangeRequest) (ChangeResult, error) {
	base, err := c.preflight(ctx, repo, request)
	if err != nil {
		return ChangeResult{}, err
	}
	apply := c.applyInIndex
	if request.needsWorktree() {
		apply = c.applyInWorktree
	}
	result, err := apply(ctx, repo, base, request)
	if err != nil {
		return result, err
	}
	if request.PullRequest == nil {
		return result, nil
	}
	pullRequest := *request.PullRequest
	pullRequest.Head, pullRequest.Base = request.Branch, base.Name
	opened, err := repo.Provider.OpenPullRequest(ctx, repo.URL, pullRequest)
	if err != nil {
		return result, fmt.Errorf("branch %s pushed, but opening the pull request failed: %w", request.Branch, err)
	}
	result.PullRequest = &opened
	return result, nil
}

func (c *Cache) preflight(ctx context.Context, repo *Repository, request ChangeRequest) (Ref, error) {
	if err := request.validate(); err != nil {
		return Ref{}, err
	}
	if request.PullRequest != nil && (repo.Provider == nil || !repo.Provider.SupportsPullRequests()) {
		return Ref{}, ErrPullRequestsUnsupported
	}
	refs, err := repo.LsRemote(WithFreshRefs(ctx))
	if err != nil {
		return Ref{}, err
	}
	base, err := refs.Resolve(request.Base)
	if err != nil {
		if request.UpdateExisting {
			return Ref{}, baseMoved(request, "absent")
		}
		return Ref{}, fmt.Errorf("change base: %w", err)
	}
	if request.PullRequest != nil && base.Kind != RefBranch {
		return Ref{}, fmt.Errorf("pull request base %q must be a branch, it is a %s", request.Base, base.Kind)
	}
	if request.BaseSHA != "" && base.SHA != request.BaseSHA {
		return Ref{}, baseMoved(request, base.SHA)
	}
	if _, exists := refs.findIn(refs.Branches, request.Branch); exists && !request.UpdateExisting {
		return Ref{}, fmt.Errorf("%w: %s", ErrBranchExists, request.Branch)
	}
	if request.Tag != nil {
		if _, exists := refs.findIn(refs.Tags, request.Tag.Name); exists {
			return Ref{}, fmt.Errorf("%w: %s", ErrTagExists, request.Tag.Name)
		}
	}
	return base, nil
}

func (r ChangeRequest) validate() error {
	if err := ValidateBranchName(r.Branch); err != nil {
		return err
	}
	if r.Base == "" {
		return errors.New("change base is required")
	}
	if r.BaseSHA != "" && !fullSHAPattern.MatchString(r.BaseSHA) {
		return fmt.Errorf("change base SHA %q must be a full 40-character lowercase commit SHA", r.BaseSHA)
	}
	if r.UpdateExisting && (r.Base != "refs/heads/"+r.Branch || r.BaseSHA == "" || r.PullRequest != nil ||
		r.Tag != nil || r.Head != "" || r.Rebase != "" || len(r.CherryPick) != 0 || len(r.Files) == 0) {
		return errors.New("updating an existing branch requires its qualified ref, reviewed SHA and file changes")
	}
	if err := r.validateContent(); err != nil {
		return err
	}
	for _, sha := range r.CherryPick {
		if !fullSHAPattern.MatchString(sha) {
			return fmt.Errorf("cherry-pick %q must be a full 40-character lowercase commit SHA", sha)
		}
	}
	if r.CherryPickMainline < 0 {
		return fmt.Errorf("invalid cherry-pick mainline %d", r.CherryPickMainline)
	}
	for _, trailer := range r.Trailers {
		if !trailerPattern.MatchString(trailer) {
			return fmt.Errorf("cherry-pick trailer %q must be one \"Key: value\" line", trailer)
		}
	}
	if r.Tag != nil {
		return ValidateTagName(r.Tag.Name)
	}
	return nil
}

// validateContent checks what the change carries: a head commit, a rebase, or
// commits to pick and files, each with the options it takes.
func (r ChangeRequest) validateContent() error {
	if r.PickDiff != nil {
		return r.validatePickDiff()
	}
	if len(r.Merge) > 0 {
		return r.validateMerge()
	}
	if err := r.Pick.validate(); err != nil {
		return err
	}
	if r.Squash && len(r.CherryPick) == 0 {
		return errors.New("squash folds the commits to cherry-pick, and the change has none")
	}
	switch {
	case r.Rebase != "":
		if !fullSHAPattern.MatchString(r.Rebase) {
			return fmt.Errorf("rebase head %q must be a full 40-character lowercase commit SHA", r.Rebase)
		}
		if r.Head != "" || len(r.Files) > 0 || len(r.CherryPick) > 0 {
			return errors.New("a rebase takes no files, commits to cherry-pick or head")
		}
		if len(r.Trailers) > 0 {
			return errors.New("a rebase keeps each commit's message: it takes no trailers")
		}
		if r.Pick != "" {
			return errors.New("a rebase takes no pick strategy")
		}
	case r.Head != "":
		if !fullSHAPattern.MatchString(r.Head) {
			return fmt.Errorf("change head %q must be a full 40-character lowercase commit SHA", r.Head)
		}
		if len(r.Files) > 0 || len(r.CherryPick) > 0 {
			return errors.New("a change to a head commit takes no files and no commits to cherry-pick")
		}
		if len(r.Trailers) > 0 {
			return errors.New("a change to a head commit pushes it as is: it takes no trailers")
		}
		if r.Pick != "" {
			return errors.New("a change to a head commit takes no pick strategy")
		}
	case len(r.Files) == 0 && len(r.CherryPick) == 0:
		return errors.New("change has no files, no commits to cherry-pick, no head and no rebase")
	}
	return nil
}

func baseMoved(request ChangeRequest, actual string) error {
	return fmt.Errorf("%w: %s is at %s, expected %s", ErrBaseMoved, request.Base, actual, request.BaseSHA)
}

// needsWorktree reports a change only a worktree can land: replayed,
// rebased, reset or merged commits. Files alone are committed without one.
func (r ChangeRequest) needsWorktree() bool {
	return r.Head != "" || r.Rebase != "" || len(r.CherryPick) > 0 || len(r.Merge) > 0 || r.PickDiff != nil
}

func (c *Cache) applyInWorktree(ctx context.Context, repo *Repository, base Ref, request ChangeRequest) (ChangeResult, error) {
	worktree, err := c.checkoutRef(ctx, repo, base, CheckoutOptions{Ephemeral: true})
	if err != nil {
		return ChangeResult{}, err
	}
	if request.BaseSHA != "" && worktree.Ref.SHA != request.BaseSHA {
		return ChangeResult{}, errors.Join(baseMoved(request, worktree.Ref.SHA), worktree.Release())
	}
	result, err := applyIn(ctx, worktree, request)
	return result, errors.Join(err, worktree.Release())
}

func applyIn(ctx context.Context, worktree *Worktree, request ChangeRequest) (ChangeResult, error) {
	if err := worktree.CreateBranch(ctx, request.Branch); err != nil {
		return ChangeResult{}, err
	}
	if err := worktree.resetToHead(ctx, request); err != nil {
		return ChangeResult{}, err
	}
	if err := worktree.rebase(ctx, request); err != nil {
		return ChangeResult{}, err
	}
	skipped, err := worktree.cherryPick(ctx, request)
	if err != nil {
		return ChangeResult{}, err
	}
	if err := worktree.squash(ctx, request, skipped); err != nil {
		return ChangeResult{}, err
	}
	if err := worktree.merge(ctx, request); err != nil {
		return ChangeResult{}, err
	}
	sha, err := commitFiles(ctx, worktree, request)
	if err != nil {
		return ChangeResult{}, err
	}
	push := PushOptions{Branch: request.Branch, createOnly: true}
	result := ChangeResult{Branch: request.Branch, CommitSHA: sha, SkippedCherryPicks: skipped}
	if request.Tag != nil {
		tag := *request.Tag
		tag.Tagger = request.Author
		if err := worktree.CreateTag(ctx, tag); err != nil {
			return ChangeResult{}, err
		}
		push.Tags, result.Tag = []string{tag.Name}, tag.Name
	}
	if err := worktree.Push(ctx, push); err != nil {
		return ChangeResult{}, err
	}
	return result, nil
}

// commitFiles commits request.Files on top of any cherry-picks and returns
// the branch head, refusing a branch that ended up with nothing on the base.
func commitFiles(ctx context.Context, worktree *Worktree, request ChangeRequest) (string, error) {
	for _, file := range request.Files {
		write := func() error { return worktree.WriteFile(file.Path, file.Content) }
		if file.Delete {
			write = func() error { return worktree.DeleteFile(file.Path) }
		}
		if err := write(); err != nil {
			return "", err
		}
	}
	if len(request.Files) > 0 {
		return worktree.Commit(ctx, CommitOptions{Message: request.Message, Author: request.Author})
	}
	head, err := run(ctx, command{dir: worktree.Dir, args: []string{"rev-parse", "--verify", "HEAD"}})
	if err != nil {
		return "", err
	}
	if head == worktree.Ref.SHA {
		return "", fmt.Errorf("change %s has nothing to push: every cherry-pick was already on %s", request.Branch, request.Base)
	}
	return head, nil
}

// resetToHead points the branch at request.Head, fetched from its source,
// once it shares history with the base and is not already on it.
func (w *Worktree) resetToHead(ctx context.Context, request ChangeRequest) error {
	if request.Head == "" {
		return nil
	}
	if err := w.fetchCommits(ctx, request.Source, []string{request.Head}); err != nil {
		return err
	}
	base, err := mergeBase(ctx, w.Dir, w.Ref.SHA, request.Head)
	if err != nil {
		return fmt.Errorf("head %s and %s: %w", request.Head, request.Base, err)
	}
	if base == request.Head {
		return fmt.Errorf("change %s has nothing to push: %s is already on %s", request.Branch, request.Head, request.Base)
	}
	_, err = run(ctx, command{dir: w.Dir, args: []string{"reset", "--quiet", "--hard", "--end-of-options", request.Head}})
	return err
}
