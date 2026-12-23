package git

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// FetchOptions configures Cache.Fetch. Refs are branches, tags and full
// commit SHAs (e.g. pull request heads), fetched in one git fetch.
type FetchOptions struct {
	Refs []Ref
}

// Fetch brings refs with their complete history into repo's mirror ahead of
// any read. It uses cached SHAs from the mirror and its pool. One remote
// fetch advances named refs and fills remaining misses. The resulting commits
// are retained in the pool, dropped from the mirror, and pinned so they
// survive gc.
func (c *Cache) Fetch(ctx context.Context, repo *Repository, options FetchOptions) (err error) {
	if len(options.Refs) == 0 {
		return errors.New("git fetch: at least one ref is required")
	}
	paths, err := c.mirrorPaths(repo)
	if err != nil {
		return err
	}
	ctx, unlock, err := paths.lockWrite(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, unlock()) }()
	if err := paths.ensure(ctx, repo); err != nil {
		return err
	}
	shas, err := fetchRefs(ctx, paths, repo, options.Refs)
	if err != nil {
		return err
	}
	if err := paths.retain(ctx, shas, true); err != nil {
		return err
	}
	if len(shas) == 0 {
		return nil
	}
	return paths.pin(ctx, shas)
}

// fetchRefs batches remote refs and returns the commits they resolved to.
func fetchRefs(ctx context.Context, paths mirrorPaths, repo *Repository, refs []Ref) ([]string, error) {
	var refspecs, shas, names []string
	var destinations []string
	for _, ref := range refs {
		names = append(names, ref.Name)
		switch ref.Kind {
		case RefBranch, RefTag, RefHead:
			spec := ref.refspec(originRemote)
			if ref.Kind == RefHead {
				spec = "+HEAD:refs/commons-cache/remote-head"
			}
			_, destination, _ := strings.Cut(spec, ":")
			refspecs = append(refspecs, spec)
			destinations = append(destinations, destination+"^{commit}")
			continue
		case RefSHA:
		default:
			return nil, fmt.Errorf("git fetch %s: unknown ref kind %q of %q", repo.URL.Redacted(), ref.Kind, ref.Name)
		}
		if !fullSHAPattern.MatchString(ref.SHA) {
			return nil, fmt.Errorf("git fetch %s: %q is not a full 40-character commit SHA", repo.URL.Redacted(), ref.SHA)
		}
		shas = append(shas, ref.SHA)
	}
	if err := requireComplete(paths.git); err != nil {
		return nil, err
	}
	for _, sha := range shas {
		if !hasCommit(ctx, paths.git, sha) {
			refspecs = append(refspecs, sha)
		}
	}
	if len(refspecs) == 0 {
		return shas, nil
	}
	options := fetchOptions{Dir: paths.git, Owner: repo, Repo: repo, Ref: Ref{Name: strings.Join(names, ", ")}, Refspecs: refspecs,
		Flags: []string{"--atomic"}, Pool: paths.poolName()}
	if paths.pool != "" {
		holds, err := paths.poolHoldsRepository(ctx)
		if err != nil {
			return nil, err
		}
		if holds {
			// --negotiation-tip does not limit the haves borrowed from an alternate.
			options.Config = []configPair{{"core.alternateRefsPrefixes", paths.ownTips()}}
		}
	}
	if _, err := fetch(ctx, options); err != nil {
		return nil, err
	}
	if len(destinations) > 0 {
		resolved, err := run(ctx, command{dir: paths.git, args: append([]string{"rev-parse", "--revs-only", "--end-of-options"}, destinations...)})
		if err != nil {
			return nil, err
		}
		shas = append(shas, lines(resolved)...)
	}
	return slices.Compact(slices.Sorted(slices.Values(shas))), nil
}
