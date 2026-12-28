package git

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

// CherryPickPreviewOptions names the commits Cache.PreviewCherryPick tries on
// Base. CherryPick are full SHAs in the order they would land; Source is the
// repository they are read from when it is not the changed one, e.g. a fork.
// PickDiff, instead of CherryPick, tries a net diff as one commit.
type CherryPickPreviewOptions struct {
	Base       string
	CherryPick []string
	PickDiff   *PickDiff
	Source     *Repository
}

// PreviewCherryPick replays the commits onto Base in memory and returns those
// whose changes are already there. For a diff it returns the original Head.
// The first commit that does not apply is a *CherryPickConflictError. Nothing is
// pushed, and the trial's objects are written to a temporary directory, never
// to a mirror or a local repository.
func (c *Cache) PreviewCherryPick(ctx context.Context, repo *Repository, options CherryPickPreviewOptions) ([]string, error) {
	picks := options.CherryPick
	switch {
	case options.PickDiff != nil && len(picks) > 0:
		return nil, errors.New("a cherry-pick preview tries commits or a diff, not both")
	case options.PickDiff != nil:
		if err := options.PickDiff.validate(); err != nil {
			return nil, err
		}
		picks = []string{options.PickDiff.Base, options.PickDiff.Head}
	case len(picks) == 0:
		return nil, errors.New("cherry-pick preview needs at least one commit")
	}
	source := cmp.Or(options.Source, repo)
	refs := []refOn{{repo, options.Base}}
	for _, sha := range picks {
		if !fullSHAPattern.MatchString(sha) {
			return nil, fmt.Errorf("cherry-pick %q must be a full 40-character lowercase commit SHA", sha)
		}
		refs = append(refs, refOn{source, sha})
	}
	var skipped []string
	err := c.readRefs(ctx, repo, refReadOptions{Refs: refs}, func(dir string, shas []string) (err error) {
		skipped, err = previewPicks(ctx, dir, shas[0], options)
		return err
	})
	return skipped, err
}

func previewPicks(ctx context.Context, dir, tip string, options CherryPickPreviewOptions) (skipped []string, err error) {
	objects, err := runLocal(ctx, dir, nil, "rev-parse", "--path-format=absolute", "--git-path", "objects")
	if err != nil {
		return nil, err
	}
	scratch, err := os.MkdirTemp("", "cherry-pick-preview-")
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(scratch)) }()
	pick := LocalCherryPickOptions{Dir: dir, Base: options.Base, env: []string{
		"GIT_OBJECT_DIRECTORY=" + filepath.Clean(scratch), "GIT_ALTERNATE_OBJECT_DIRECTORIES=" + strconv.Quote(objects),
		"GIT_COMMITTER_NAME=preview", "GIT_COMMITTER_EMAIL=preview@localhost"}}
	if options.PickDiff != nil {
		return options.PickDiff.preview(ctx, pick, tip)
	}
	for _, sha := range options.CherryPick {
		next, err := pickLocal(ctx, pick, tip, sha)
		if _, empty := errors.AsType[*CherryPickEmptyError](err); empty {
			skipped = append(skipped, sha)
			continue
		}
		if err != nil {
			return nil, err
		}
		tip = next
	}
	return skipped, nil
}
