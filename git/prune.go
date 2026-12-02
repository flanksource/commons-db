package git

import (
	"context"
	"fmt"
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
// branch, remote-tracking branch or tag. The deletion is a compare-and-swap
// against the tip it checked, so a branch that moved meanwhile is kept, and the
// branch's config section goes with it as `git branch -D` would.
func PruneBranch(ctx context.Context, options PruneBranchOptions) (PruneResult, error) {
	if err := ValidateBranchName(options.Branch); err != nil {
		return PruneResult{}, err
	}
	ref := "refs/heads/" + options.Branch
	tip, err := run(ctx, command{dir: options.Repository, args: []string{"for-each-ref", "--format=%(objectname)", ref}})
	if err != nil {
		return PruneResult{}, err
	}
	if tip == "" {
		return PruneResult{Reason: fmt.Sprintf("%s has no branch %s", options.Repository, options.Branch)}, nil
	}
	worktrees, err := listWorktrees(ctx, options.Repository)
	if err != nil {
		return PruneResult{}, err
	}
	for _, worktree := range worktrees {
		if worktree.Branch == ref {
			return PruneResult{Reason: fmt.Sprintf("%s is checked out in %s", options.Branch, worktree.Path)}, nil
		}
	}
	if reason, err := unheldCommits(ctx, options.Repository, tip, options.Branch); err != nil || reason != "" {
		return PruneResult{Reason: reason}, err
	}
	if _, err := run(ctx, command{dir: options.Repository, args: []string{"update-ref", "-m", "prune: commits held elsewhere", "-d", ref, tip}}); err != nil {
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
// branch, when asked for, is then pruned with PruneBranch's checks.
func PruneWorktree(ctx context.Context, options PruneWorktreeOptions) (WorktreePruneResult, error) {
	worktree, reason, err := prunableWorktree(ctx, options.Repository, options.Path)
	if err != nil || reason != "" {
		return WorktreePruneResult{Worktree: PruneResult{Reason: reason}}, err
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
		reason, err := unheldCommits(ctx, repository, worktree.Head, "")
		return worktree, reason, err
	}
	return listedWorktree{}, fmt.Sprintf("%s is not a worktree of %s", path, repository), nil
}

// unheldCommits is why tip cannot be dropped: the count of its commits that no
// branch other than the local branch exceptBranch, remote-tracking branch or tag
// reaches; "" when none. git's --exclude takes the short name for --branches
// and applies only to the --branches that follows it.
func unheldCommits(ctx context.Context, repository, tip, exceptBranch string) (string, error) {
	args := []string{"rev-list", "--count", tip, "--not"}
	if exceptBranch != "" {
		args = append(args, "--exclude="+exceptBranch)
	}
	count, err := run(ctx, command{dir: repository, args: append(args, "--branches", "--remotes", "--tags")})
	if err != nil || count == "0" {
		return "", err
	}
	return fmt.Sprintf("%s commits are on no other branch, remote-tracking branch or tag", count), nil
}

type listedWorktree struct {
	Path, Head, Branch string
	Locked             bool
}

// listWorktrees parses `git worktree list --porcelain -z`; the primary checkout
// comes first.
func listWorktrees(ctx context.Context, repository string) ([]listedWorktree, error) {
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
	prefix := strings.ToLower("branch." + branch + ".")
	for _, name := range strings.Split(names, "\n") {
		if strings.HasPrefix(strings.ToLower(name), prefix) {
			_, err := run(ctx, command{dir: repository, args: []string{"config", "--local", "--remove-section", "branch." + branch}})
			return err
		}
	}
	return nil
}
