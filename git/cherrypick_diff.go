package git

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// PickDiff is the net change from Base to Head, both full commit SHAs, picked
// as one commit named Message: what a branch changes since it left its own
// base, however many commits, or merges of that base, it holds.
type PickDiff struct {
	Base    string
	Head    string
	Message string
}

func (d PickDiff) validate() error {
	for _, sha := range []string{d.Base, d.Head} {
		if !fullSHAPattern.MatchString(sha) {
			return fmt.Errorf("pick diff %q must be a full 40-character lowercase commit SHA", sha)
		}
	}
	if strings.TrimSpace(d.Message) == "" {
		return errors.New("a pick diff needs a message")
	}
	return nil
}

func (r ChangeRequest) validatePickDiff() error {
	if r.Head != "" || r.Rebase != "" || len(r.CherryPick) > 0 || len(r.Merge) > 0 || len(r.Files) > 0 || r.Pick != "" || r.Squash || r.CherryPickMainline != 0 {
		return errors.New("a pick diff takes no other content, pick strategy or squash")
	}
	return r.PickDiff.validate()
}

// commit writes the diff as one commit into dir's object store under env and
// returns its SHA: Head's tree with Base as its only parent.
func (d PickDiff) commit(ctx context.Context, dir string, env []string) (string, error) {
	tree, err := run(ctx, command{dir: dir, env: env, args: []string{"rev-parse", "--verify", "--end-of-options", d.Head + "^{tree}"}})
	if err != nil {
		return "", fmt.Errorf("pick diff head %s: %w", d.Head, err)
	}
	sha, err := run(ctx, command{dir: dir, env: env, stdin: []byte(d.Message + "\n"),
		args: []string{"commit-tree", "-p", d.Base, "-F", "-", "--end-of-options", tree}})
	if err != nil {
		return "", fmt.Errorf("pick diff %s..%s: %w", d.Base, d.Head, err)
	}
	return sha, nil
}

// named reports a failed pick of the diff's commit as one of Head: nobody
// else knows the commit itself.
func (d PickDiff) named(err error) error {
	if conflict, ok := errors.AsType[*CherryPickConflictError](err); ok {
		conflict.Commit = d.Head
	}
	if empty, ok := errors.AsType[*CherryPickEmptyError](err); ok {
		empty.Commit = d.Head
	}
	return err
}

// preview tries the diff on tip under pick, returning Head when tip already
// has the change.
func (d PickDiff) preview(ctx context.Context, pick LocalCherryPickOptions, tip string) ([]string, error) {
	author := append(slices.Clone(pick.env), "GIT_AUTHOR_NAME=preview", "GIT_AUTHOR_EMAIL=preview@localhost")
	sha, err := d.commit(ctx, pick.Dir, localEnv(author))
	if err != nil {
		return nil, err
	}
	_, err = pickLocal(ctx, pick, tip, sha)
	if _, empty := errors.AsType[*CherryPickEmptyError](err); empty {
		return []string{d.Head}, nil
	}
	return nil, d.named(err)
}

// pickDiff lands request.PickDiff on the worktree's branch by request.Author.
func (w *Worktree) pickDiff(ctx context.Context, request ChangeRequest) ([]string, error) {
	diff := *request.PickDiff
	if err := w.fetchCommits(ctx, request.Source, []string{diff.Base, diff.Head}); err != nil {
		return nil, err
	}
	author, err := request.Author.env()
	if err != nil {
		return nil, err
	}
	env := append(baseEnv(), author...)
	sha, err := diff.commit(ctx, w.Dir, env)
	if err != nil {
		return nil, err
	}
	landed, err := w.pickOne(ctx, pickOptions{Env: env, Request: request, SHA: sha})
	if err != nil {
		return nil, diff.named(err)
	}
	if !landed {
		return []string{diff.Head}, nil
	}
	return nil, w.appendTrailers(ctx, env, request.Trailers)
}
