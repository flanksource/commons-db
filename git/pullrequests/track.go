package pullrequests

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/flanksource/clicky/cache/collection"

	"github.com/flanksource/commons-db/git"
)

// listThreshold is how many pull requests a re-read fetches one by one; more
// than it are read from one list of the open pull requests.
const listThreshold = 5

// track compares scope's pull request refs on the remote with the refs its
// rows were read at, and re-reads the pull requests whose refs moved or
// vanished, the ones above the scope's high-water mark, and every open one
// once OpenRefresh has passed. A scope not loaded yet is loaded instead.
func (c *Collection) track(ctx context.Context, scope string) error {
	tracked, err := c.load(ctx, scope)
	if err != nil {
		return err
	}
	tracked.mu.Lock()
	defer tracked.mu.Unlock()
	refs, err := tracked.repo.LsRemote(git.WithFreshRefs(ctx))
	if err != nil {
		return fmt.Errorf("track the pull requests of %s: %w", scope, err)
	}
	held, err := c.held(ctx, scope)
	if err != nil {
		return err
	}
	state, _, err := c.states.Lookup(ctx, collection.Key{ID: scope})
	if err != nil {
		return fmt.Errorf("read the tracking state of %s: %w", scope, err)
	}
	signatures := signaturesOf(refs)
	reread := map[int]bool{}
	for number, row := range held {
		if signatures[number] != row.Refs {
			reread[number] = true
		}
	}
	if time.Since(tracked.swept) >= c.opts.OpenRefresh {
		for number, row := range held {
			if row.State == git.PullRequestOpen {
				reread[number] = true
			}
		}
		tracked.swept = time.Now()
	}
	for number := range signatures {
		if _, ok := held[number]; !ok && number > state.HighWater {
			reread[number] = true
		}
	}
	if err := c.reread(ctx, scope, tracked.repo, signatures, held, slices.Sorted(maps.Keys(reread))); err != nil {
		return err
	}
	return c.raiseHighWater(ctx, scope, state, signatures)
}

// get returns pull request number of scope from L0, reading and storing it
// from the provider when scope does not hold it.
func (c *Collection) get(ctx context.Context, scope string, number int) (PullRequest, error) {
	tracked, err := c.load(ctx, scope)
	if err != nil {
		return PullRequest{}, err
	}
	key := collection.Key{Scope: scope, ID: strconv.Itoa(number)}
	if held, found, err := c.Lookup(ctx, key); err != nil || found {
		return held, err
	}
	tracked.mu.Lock()
	defer tracked.mu.Unlock()
	if held, found, err := c.Lookup(ctx, key); err != nil || found {
		return held, err
	}
	return c.readOne(ctx, scope, tracked.repo, number, nil)
}

// refresh reads pull request number of scope from the provider and stores it.
func (c *Collection) refresh(ctx context.Context, scope string, number int) (PullRequest, error) {
	tracked, err := c.load(ctx, scope)
	if err != nil {
		return PullRequest{}, err
	}
	tracked.mu.Lock()
	defer tracked.mu.Unlock()
	held := map[int]PullRequest{}
	previous, found, err := c.Lookup(ctx, collection.Key{Scope: scope, ID: strconv.Itoa(number)})
	if err != nil {
		return PullRequest{}, err
	}
	if found {
		held[number] = previous
	}
	return c.readOne(ctx, scope, tracked.repo, number, held)
}

// readOne reads pull request number from repo's provider, stamped with the refs
// the remote advertises for it, and stores it unless held holds it unchanged.
func (c *Collection) readOne(ctx context.Context, scope string, repo *git.Repository, number int, held map[int]PullRequest) (PullRequest, error) {
	pull, err := repo.Provider.GetPullRequest(ctx, repo.URL, number)
	var apiErr *git.APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
		return PullRequest{}, fmt.Errorf("%w: pull request %d of %s", collection.ErrNotFound, number, scope)
	}
	if err != nil {
		return PullRequest{}, fmt.Errorf("read pull request %d of %s: %w", number, scope, err)
	}
	refs, err := repo.LsRemote(ctx)
	if err != nil {
		return PullRequest{}, fmt.Errorf("list the pull request refs of %s: %w", scope, err)
	}
	if held == nil {
		held = map[int]PullRequest{}
	}
	read := row(scope, repo, pull, signaturesOf(refs)[number])
	if err := c.store(ctx, held, read); err != nil {
		return PullRequest{}, err
	}
	return read, nil
}

// reconcile lists scope's open pull requests and at most History closed and
// History merged ones closed within HistoryWindow, and re-reads every held
// open one no longer listed open.
func (c *Collection) reconcile(ctx context.Context, scope string, repo *git.Repository) error {
	refs, err := repo.LsRemote(git.WithFreshRefs(ctx))
	if err != nil {
		return fmt.Errorf("list the pull request refs of %s: %w", scope, err)
	}
	held, err := c.held(ctx, scope)
	if err != nil {
		return err
	}
	signatures := signaturesOf(refs)
	listed := map[int]bool{}
	since := time.Now().Add(-c.opts.HistoryWindow)
	for _, list := range []git.ListPullRequestsOptions{
		{State: git.PullRequestOpen, Limit: AllOpen},
		{State: git.PullRequestClosed, Limit: c.opts.History, ClosedSince: since},
		{State: git.PullRequestMerged, Limit: c.opts.History, ClosedSince: since},
	} {
		pulls, err := repo.Provider.ListPullRequests(ctx, repo.URL, list)
		if err != nil {
			return fmt.Errorf("list the %s pull requests of %s: %w", list.State, scope, err)
		}
		for _, pull := range pulls {
			listed[pull.Number] = true
			if err := c.store(ctx, held, row(scope, repo, pull, signatures[pull.Number])); err != nil {
				return err
			}
		}
	}
	var stale []int
	for number, row := range held {
		if row.State == git.PullRequestOpen && !listed[number] {
			stale = append(stale, number)
		}
	}
	if err := c.reread(ctx, scope, repo, signatures, held, slices.Sorted(slices.Values(stale))); err != nil {
		return err
	}
	state := scopeState{Scope: scope, HighWater: highWater(0, slices.Collect(maps.Keys(signatures)), slices.Collect(maps.Keys(listed)))}
	if err := c.states.Put(ctx, state); err != nil {
		return fmt.Errorf("store the tracking state of %s: %w", scope, err)
	}
	return nil
}

// reread reads numbers from the provider: a changed row is stored, one the
// provider no longer knows deleted.
func (c *Collection) reread(ctx context.Context, scope string, repo *git.Repository, signatures map[int]string, held map[int]PullRequest, numbers []int) error {
	if len(numbers) == 0 {
		return nil
	}
	read, err := readPullRequests(ctx, repo, numbers)
	if err != nil {
		return fmt.Errorf("re-read pull requests %v of %s: %w", numbers, scope, err)
	}
	for _, number := range numbers {
		pull, found := read[number]
		if !found {
			if _, ok := held[number]; ok {
				if err := c.Delete(ctx, collection.Key{Scope: scope, ID: strconv.Itoa(number)}); err != nil {
					return fmt.Errorf("drop pull request %d of %s: %w", number, scope, err)
				}
			}
			continue
		}
		if err := c.store(ctx, held, row(scope, repo, pull, signatures[number])); err != nil {
			return err
		}
	}
	return nil
}

// readPullRequests reads numbers, from one list of the open pull requests when
// there are more than listThreshold, the rest one by one. A number missing from
// the result is one the provider no longer knows.
func readPullRequests(ctx context.Context, repo *git.Repository, numbers []int) (map[int]git.PullRequest, error) {
	read := map[int]git.PullRequest{}
	if len(numbers) > listThreshold {
		open, err := repo.Provider.ListPullRequests(ctx, repo.URL, git.ListPullRequestsOptions{State: git.PullRequestOpen, Limit: AllOpen})
		if err != nil {
			return nil, err
		}
		for _, pull := range open {
			if slices.Contains(numbers, pull.Number) {
				read[pull.Number] = pull
			}
		}
	}
	for _, number := range numbers {
		if _, ok := read[number]; ok {
			continue
		}
		pull, err := repo.Provider.GetPullRequest(ctx, repo.URL, number)
		var apiErr *git.APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
			continue
		}
		if err != nil {
			return nil, err
		}
		read[number] = pull
	}
	return read, nil
}

// store writes row unless held already holds it unchanged, so an unchanged
// pull request produces no change event.
func (c *Collection) store(ctx context.Context, held map[int]PullRequest, row PullRequest) error {
	if previous, ok := held[row.Number]; ok {
		same, err := sameRow(previous, row)
		if err != nil {
			return err
		}
		if same {
			return nil
		}
	}
	if err := c.Put(ctx, row); err != nil {
		return fmt.Errorf("store pull request %d of %s: %w", row.Number, row.Scope, err)
	}
	held[row.Number] = row
	return nil
}

func sameRow(a, b PullRequest) (bool, error) {
	left, err := json.Marshal(a)
	if err != nil {
		return false, fmt.Errorf("encode pull request %d: %w", a.Number, err)
	}
	right, err := json.Marshal(b)
	if err != nil {
		return false, fmt.Errorf("encode pull request %d: %w", b.Number, err)
	}
	return string(left) == string(right), nil
}

// held is every row scope holds, by number.
func (c *Collection) held(ctx context.Context, scope string) (map[int]PullRequest, error) {
	page, err := c.Query(ctx, collection.Query[PullRequest]{Scopes: []string{scope}})
	if err != nil {
		return nil, fmt.Errorf("read the held pull requests of %s: %w", scope, err)
	}
	held := make(map[int]PullRequest, len(page.Items))
	for _, row := range page.Items {
		held[row.Number] = row
	}
	return held, nil
}

func (c *Collection) raiseHighWater(ctx context.Context, scope string, state scopeState, signatures map[int]string) error {
	next := scopeState{Scope: scope, HighWater: highWater(state.HighWater, slices.Collect(maps.Keys(signatures)))}
	if next == state {
		return nil
	}
	if err := c.states.Put(ctx, next); err != nil {
		return fmt.Errorf("store the tracking state of %s: %w", scope, err)
	}
	return nil
}

func highWater(from int, numbers ...[]int) int {
	for _, list := range numbers {
		for _, number := range list {
			from = max(from, number)
		}
	}
	return from
}

func signaturesOf(refs git.RemoteRefs) map[int]string {
	signatures := make(map[int]string, len(refs.PullRequests))
	for _, ref := range refs.PullRequests {
		signatures[ref.Number] = ref.Signature()
	}
	return signatures
}
