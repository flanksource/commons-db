// Pushing from a Bare: a branch created on a remote that has none of that name, or moved from the
// commit the caller expects it at.
package git

import (
	"context"
	"fmt"
)

// CreateBranch creates branch on remote at sha, a commit b has. A branch remote already has, even one
// created since b was last fetched, is never moved: it's ErrBranchExists.
func (b *Bare) CreateBranch(ctx context.Context, remote *Repository, branch, sha string) error {
	refs, err := remote.LsRemote(WithFreshRefs(ctx))
	if err != nil {
		return fmt.Errorf("list the branches of %s: %w", remote.URL.Redacted(), err)
	}
	for _, existing := range refs.Branches {
		if existing.Name == branch {
			return fmt.Errorf("create branch %s on %s: %w", branch, remote.URL.Redacted(), ErrBranchExists)
		}
	}
	// The lease refuses a branch created between the listing and the push.
	if err := push(ctx, b.Dir, remote, PushOptions{Branch: branch, Commit: sha, createOnly: true}); err != nil {
		return fmt.Errorf("create branch %s on %s: %w", branch, remote.URL.Redacted(), err)
	}
	return nil
}

// MoveBranch moves branch on remote from the commit from to to, a commit b has. A branch that isn't at
// from on remote is left where it is.
func (b *Bare) MoveBranch(ctx context.Context, remote *Repository, branch, from, to string) error {
	if err := push(ctx, b.Dir, remote, PushOptions{Branch: branch, Commit: to, Force: true, ExpectedSHA: from}); err != nil {
		return fmt.Errorf("move branch %s on %s from %s to %s: %w", branch, remote.URL.Redacted(), from, to, err)
	}
	return nil
}
