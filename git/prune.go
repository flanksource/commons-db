package git

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// PruneResult says whether a prune removed its target and, when it kept it,
// why removing it would have lost something.
type PruneResult struct {
	Removed bool   `json:"removed"`
	Reason  string `json:"reason,omitempty"`
}

// PruneBranchOptions names the local branch of Repository to prune.
type PruneBranchOptions struct {
	Repository string
	Branch     string
}

// PruneBranch deletes a local branch only when that loses nothing: no worktree
// has it checked out and every commit it holds is reachable from another
// branch, remote-tracking branch or tag. Symbolic refs never count as holders,
// and a symbolic branch is never pruned. The deletion is one ref transaction
// that compare-and-swaps the branch at the tip it checked and verifies every
// holder at the OID it read, so a branch or holder that moved or vanished
// meanwhile (including through a concurrent prune) fails the prune instead of
// dropping the last ref to a commit. The branch's config section goes with it as
// `git branch -D` would.
func PruneBranch(ctx context.Context, options PruneBranchOptions) (PruneResult, error) {
	if err := ValidateBranchName(options.Branch); err != nil {
		return PruneResult{}, err
	}
	ref := "refs/heads/" + options.Branch
	refs, err := listRefs(ctx, options.Repository)
	if err != nil {
		return PruneResult{}, err
	}
	candidate := slices.IndexFunc(refs, func(r listedRef) bool { return r.Name == ref })
	if candidate < 0 {
		return PruneResult{Reason: fmt.Sprintf("%s has no branch %s", options.Repository, options.Branch)}, nil
	}
	if target := refs[candidate].Symref; target != "" {
		return PruneResult{Reason: fmt.Sprintf("%s is a symbolic ref to %s", options.Branch, target)}, nil
	}
	tip := refs[candidate].OID
	worktrees, err := listWorktrees(ctx, options.Repository)
	if err != nil {
		return PruneResult{}, err
	}
	for _, worktree := range worktrees {
		if worktree.Branch == ref {
			return PruneResult{Reason: fmt.Sprintf("%s is checked out in %s", options.Branch, worktree.Path)}, nil
		}
	}
	held := holdingRefs(refs, ref)
	if reason, err := unheldCommits(ctx, options.Repository, tip, held); err != nil || reason != "" {
		return PruneResult{Reason: reason}, err
	}
	transaction := new(strings.Builder)
	for _, holder := range held {
		fmt.Fprintf(transaction, "verify %s %s\n", holder.Name, holder.OID)
	}
	fmt.Fprintf(transaction, "delete %s %s\n", ref, tip)
	if _, err := run(ctx, command{dir: options.Repository, stdin: []byte(transaction.String()), args: []string{"update-ref", "--no-deref", "-m", "prune: commits held elsewhere", "--stdin"}}); err != nil {
		return PruneResult{}, err
	}
	return PruneResult{Removed: true}, removeBranchConfig(ctx, options.Repository, options.Branch)
}

// PruneWorktreeOptions names the linked worktree of Repository at Path to
// prune; Branch also prunes the branch it had checked out.
type PruneWorktreeOptions struct {
	Repository string
	Path       string
	Branch     bool
}

// WorktreePruneResult is what PruneWorktree did to the worktree and, when asked,
// to its branch.
type WorktreePruneResult struct {
	Worktree PruneResult `json:"worktree"`
	Branch   PruneResult `json:"branch"`
}

// PruneWorktree removes a linked worktree only when that loses nothing: it is
// not the primary checkout, not locked, has no uncommitted or untracked
// changes, and a detached HEAD's commits are reachable from another ref. Its
// branch, when asked for, is then pruned with PruneBranch's checks. A detached
// worktree's HEAD is locked, as git does to update it, and revalidated under
// that lock, so nothing can commit in it before its removal completes.
func PruneWorktree(ctx context.Context, options PruneWorktreeOptions) (WorktreePruneResult, error) {
	worktree, reason, err := prunableWorktree(ctx, options.Repository, options.Path)
	if err != nil || reason != "" {
		return WorktreePruneResult{Worktree: PruneResult{Reason: reason}}, err
	}
	if worktree.Branch == "" {
		unlock, err := lockWorktreeHead(ctx, worktree.Path)
		if err != nil {
			return WorktreePruneResult{}, err
		}
		defer unlock()
		if worktree, reason, err = prunableWorktree(ctx, options.Repository, options.Path); err != nil || reason != "" {
			return WorktreePruneResult{Worktree: PruneResult{Reason: reason}}, err
		}
	}
	if _, err := run(ctx, command{dir: options.Repository, args: []string{"worktree", "remove", "--", worktree.Path}}); err != nil {
		return WorktreePruneResult{}, err
	}
	result := WorktreePruneResult{Worktree: PruneResult{Removed: true}}
	if !options.Branch {
		return result, nil
	}
	if worktree.Branch == "" {
		result.Branch.Reason = "the worktree had a detached HEAD"
		return result, nil
	}
	result.Branch, err = PruneBranch(ctx, PruneBranchOptions{Repository: options.Repository, Branch: strings.TrimPrefix(worktree.Branch, "refs/heads/")})
	return result, err
}

// prunableWorktree finds the worktree at path and the reason, if any, removing
// it would lose something.
func prunableWorktree(ctx context.Context, repository, path string) (listedWorktree, string, error) {
	worktrees, err := listWorktrees(ctx, repository)
	if err != nil {
		return listedWorktree{}, "", err
	}
	for i, worktree := range worktrees {
		if worktree.Path != path {
			continue
		}
		switch {
		case i == 0:
			return worktree, path + " is the primary checkout", nil
		case worktree.Locked:
			return worktree, path + " is locked", nil
		}
		status, err := run(ctx, command{dir: path, args: []string{"status", "--porcelain=v1", "--untracked-files=all"}})
		if err != nil {
			return worktree, "", err
		}
		if status != "" {
			return worktree, fmt.Sprintf("%s has %d uncommitted or untracked paths", path, len(strings.Split(status, "\n"))), nil
		}
		if worktree.Branch != "" {
			return worktree, "", nil
		}
		refs, err := listRefs(ctx, repository)
		if err != nil {
			return worktree, "", err
		}
		reason, err := unheldCommits(ctx, repository, worktree.Head, holdingRefs(refs, ""))
		return worktree, reason, err
	}
	return listedWorktree{}, fmt.Sprintf("%s is not a worktree of %s", path, repository), nil
}

// unheldCommits is why tip cannot be dropped: the count of its commits that no
// holder reaches; "" when none.
func unheldCommits(ctx context.Context, repository, tip string, holders []listedRef) (string, error) {
	revisions := new(strings.Builder)
	revisions.WriteString(tip + "\n")
	for _, holder := range holders {
		revisions.WriteString("^" + holder.OID + "\n")
	}
	count, err := run(ctx, command{dir: repository, stdin: []byte(revisions.String()), args: []string{"rev-list", "--count", "--stdin"}})
	if err != nil || count == "0" {
		return "", err
	}
	return fmt.Sprintf("%s commits are on no other branch, remote-tracking branch or tag", count), nil
}

type listedRef struct {
	Name, OID, Symref string
}

// listRefs lists the local branches, remote-tracking branches and tags whose
// objects are commits or tags, so each can be handed to rev-list as a revision.
func listRefs(ctx context.Context, repository string) ([]listedRef, error) {
	listed, err := run(ctx, command{dir: repository, args: []string{
		"for-each-ref", "--format=%(refname)%09%(objectname)%09%(symref)%09%(objecttype)",
		"refs/heads", "refs/remotes", "refs/tags",
	}})
	if err != nil || listed == "" {
		return nil, err
	}
	var refs []listedRef
	for _, line := range strings.Split(listed, "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) != 4 {
			return nil, fmt.Errorf("git for-each-ref: unexpected line %q", line)
		}
		if fields[3] == "commit" || fields[3] == "tag" {
			refs = append(refs, listedRef{Name: fields[0], OID: fields[1], Symref: fields[2]})
		}
	}
	return refs, nil
}

// holdingRefs are the refs that can hold commits independently of except:
// symbolic refs are excluded because they vanish or dangle with their target.
func holdingRefs(refs []listedRef, except string) []listedRef {
	return slices.DeleteFunc(slices.Clone(refs), func(r listedRef) bool { return r.Symref != "" || r.Name == except })
}

// lockWorktreeHead takes the HEAD.lock git itself takes to update a worktree's
// HEAD, so a commit in it fails until the returned unlock runs (or the worktree
// is removed, which deletes the lock with the rest of its git dir).
func lockWorktreeHead(ctx context.Context, worktreePath string) (func(), error) {
	gitDir, err := run(ctx, command{dir: worktreePath, args: []string{"rev-parse", "--absolute-git-dir"}})
	if err != nil {
		return nil, err
	}
	lock := filepath.Join(gitDir, "HEAD.lock")
	file, err := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, fmt.Errorf("cannot lock HEAD of %s: %w", worktreePath, err)
	}
	if err := file.Close(); err != nil {
		return nil, err
	}
	return func() { _ = os.Remove(lock) }, nil
}

type listedWorktree struct {
	Path, Head, Branch string
	Locked             bool
}

// listWorktrees parses `git worktree list --porcelain -z`; the primary checkout
// comes first.
func listWorktrees(ctx context.Context, repository string) ([]listedWorktree, error) {
	if err := requireGitFeature(ctx, gitWorktreeListNUL); err != nil {
		return nil, err
	}
	listed, err := run(ctx, command{dir: repository, args: []string{"worktree", "list", "--porcelain", "-z"}})
	if err != nil {
		return nil, err
	}
	var worktrees []listedWorktree
	for _, field := range strings.Split(listed, "\x00") {
		name, value, _ := strings.Cut(field, " ")
		if name == "worktree" {
			worktrees = append(worktrees, listedWorktree{Path: value})
			continue
		}
		if len(worktrees) == 0 {
			continue
		}
		current := &worktrees[len(worktrees)-1]
		switch name {
		case "HEAD":
			current.Head = value
		case "branch":
			current.Branch = value
		case "locked":
			current.Locked = true
		}
	}
	return worktrees, nil
}

func removeBranchConfig(ctx context.Context, repository, branch string) error {
	names, err := run(ctx, command{dir: repository, args: []string{"config", "--local", "--list", "--name-only"}})
	if err != nil {
		return err
	}
	for _, name := range strings.Split(names, "\n") {
		// Names are branch.<subsection>.<key>; the subsection may itself contain dots.
		subsection, ok := strings.CutPrefix(name, "branch.")
		if last := strings.LastIndex(subsection, "."); ok && last >= 0 && subsection[:last] == branch {
			_, err := run(ctx, command{dir: repository, args: []string{"config", "--local", "--remove-section", "branch." + branch}})
			return err
		}
	}
	return nil
}
