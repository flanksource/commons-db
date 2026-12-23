package git

import (
	"context"
	"errors"
	"fmt"
	"os"
)

type OrphanOptions struct {
	Branch  string
	Message string
	Author  Signature
	Files   []FileChange
}

// CreateOrphan publishes a parentless tree only if the remote branch is absent.
func (c *Cache) CreateOrphan(ctx context.Context, repo *Repository, o OrphanOptions) (sha string, err error) {
	if err = ValidateBranchName(o.Branch); err != nil {
		return "", err
	}
	if len(o.Files) == 0 || c.Root == "" || repo == nil {
		return "", fmt.Errorf("orphan requires files, cache root and repository")
	}
	if err = os.MkdirAll(c.Root, 0755); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(c.Root, "orphan-")
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	if err = ensureMirror(ctx, dir); err != nil {
		return "", err
	}
	sha, err = commitInIndex(ctx, indexTarget{Directory: dir, Scratch: c.Root}, "",ChangeRequest{Branch: o.Branch, Author: o.Author, Files: o.Files, Message: o.Message})
	if err != nil {
		return "", err
	}
	return sha, (&Bare{Dir: dir}).CreateBranch(ctx, repo, o.Branch, sha)
}
