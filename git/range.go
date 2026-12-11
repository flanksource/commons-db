package git

import (
	"context"
	"fmt"
	"strings"
)

// Range is the revisions a diff runs between, as git writes them: Base..Head
// diffs Head from Base itself, Base...Head (ThreeDot) diffs it from their merge
// base, so changes Base gained after Head branched are not Head's.
type Range struct {
	Base, Head string
	ThreeDot   bool
}

// String renders r in git's range syntax.
func (r Range) String() string {
	if r.ThreeDot {
		return r.Base + "..." + r.Head
	}
	return r.Base + ".." + r.Head
}

// ParseRange reads a git range ("a...b" or "a..b"); ranged is false for a
// single revision. An empty side is kept empty: what it defaults to (HEAD for
// a local source) is the caller's.
func ParseRange(revision string) (r Range, ranged bool, err error) {
	separator := ".."
	if strings.Contains(revision, "...") {
		separator = "..."
	}
	base, head, ranged := strings.Cut(revision, separator)
	if !ranged {
		return Range{}, false, nil
	}
	if strings.Contains(base, "..") || strings.Contains(head, "..") {
		return Range{}, false, fmt.Errorf("%w: range %q has more than one separator", ErrInvalidSource, revision)
	}
	return Range{Base: base, Head: head, ThreeDot: separator == "..."}, true, nil
}

// Range is the pull request's diff: its head commit from the merge base with
// its base branch, as the provider shows the pull request's changes.
func (p PullRequest) Range() (Range, error) {
	if p.HeadSHA == "" || p.Base == "" {
		return Range{}, fmt.Errorf("pull request #%d needs a head commit and a base branch for its diff, got head %q and base %q", p.Number, p.HeadSHA, p.Base)
	}
	return Range{Base: "refs/heads/" + strings.TrimPrefix(p.Base, "refs/heads/"), Head: p.HeadSHA, ThreeDot: true}, nil
}

// ResolvedRange is a Range pinned to commits. BaseTip and Head are what its
// refs resolved to, MergeBase their best common ancestor, Ahead and Behind
// the commits only Head and only BaseTip have. Base is where the range's
// diff starts: MergeBase for three dots, BaseTip for two.
type ResolvedRange struct {
	Base, Head, BaseTip, MergeBase string
	Ahead, Behind                  int
}

// ResolveRange pins r's refs in repo with one fetch; refs without a common
// ancestor fail with ErrUnrelatedHistories.
func (c *Cache) ResolveRange(ctx context.Context, repo *Repository, r Range) (ResolvedRange, error) {
	load := func(ctx context.Context) (ResolvedRange, error) { return c.readRange(ctx, repo, r) }
	if !pinnedPair(r.Base, r.Head) {
		return load(ctx)
	}
	return cachedRead(ctx, c.Root, repo, "range", r, load)
}

func (c *Cache) readRange(ctx context.Context, repo *Repository, r Range) (ResolvedRange, error) {
	if r.Base == "" || r.Head == "" {
		return ResolvedRange{}, fmt.Errorf("%w: range %q needs a base and a head", ErrInvalidSource, r)
	}
	var resolved ResolvedRange
	err := c.readRefs(ctx, repo, refReadOptions{Refs: []refOn{{repo, r.Base}, {repo, r.Head}}}, func(mirror string, shas []string) error {
		resolved.BaseTip, resolved.Head = shas[0], shas[1]
		counts, err := run(ctx, command{dir: mirror, args: []string{"rev-list", "--left-right", "--count", "--end-of-options", resolved.BaseTip + "..." + resolved.Head}})
		if err != nil {
			return err
		}
		if _, err := fmt.Sscanf(counts, "%d\t%d", &resolved.Behind, &resolved.Ahead); err != nil {
			return fmt.Errorf("parse rev-list counts %q: %w", counts, err)
		}
		if resolved.MergeBase, err = mergeBase(ctx, mirror, resolved.BaseTip, resolved.Head); err != nil {
			return fmt.Errorf("%s: %w", r, err)
		}
		return nil
	})
	if err != nil {
		return ResolvedRange{}, err
	}
	resolved.Base = resolved.BaseTip
	if r.ThreeDot {
		resolved.Base = resolved.MergeBase
	}
	return resolved, nil
}
