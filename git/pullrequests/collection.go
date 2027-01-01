// Package pullrequests keeps every repository's pull requests as a clicky L0
// collection, tracked by the pull request refs the remote advertises.
//
// A scope is one repository, named by the caller and resolved by
// Options.Open. Its first read lists the open pull requests and up to History
// closed and History merged ones closed within HistoryWindow. From then on
// Track compares one ls-remote of the pull request refs with the refs each
// row was read at and re-reads only
// the pull requests whose refs moved, appeared above the scope's high-water
// mark, or vanished. Refs do not show a title, label or state change that
// moves no ref (a GitLab merge request keeps its head ref once merged), so
// Track also re-reads every open pull request once per OpenRefresh, in one
// list call.
package pullrequests

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/flanksource/clicky/cache"
	"github.com/flanksource/clicky/cache/collection"

	"github.com/flanksource/commons-db/git"
)

const (
	// Namespace is the collection's L2 namespace.
	Namespace       = "commons-db:git:pullrequests:v1"
	scopesNamespace = "commons-db:git:pullrequests:scopes:v1"

	DefaultInterval      = time.Minute
	DefaultOpenRefresh   = 15 * time.Minute
	DefaultLiveInterval  = 15 * time.Minute
	DefaultHistory       = 50
	DefaultHistoryWindow = 7 * 24 * time.Hour

	// AllOpen is the list limit that reads every open pull request.
	AllOpen = math.MaxInt

	// recordTTL bounds how long a row outlives its last write in L2: a
	// closed pull request no listing returns any more ages out after it.
	recordTTL = 30 * 24 * time.Hour
)

// PullRequest is one pull request of a scope as its provider last returned
// it. Refs is the signature (git.PullRequestRef.Signature) of the refs the
// remote advertised for it when it was read, empty when it advertised none.
// Fork is a head outside the repository, judged by the provider's own name for
// it (Azure DevOps reports Project/Name, which a configured name need not
// spell the same way), or a head whose repository the provider no longer knows.
type PullRequest struct {
	git.PullRequest
	Scope string `json:"scope"`
	Refs  string `json:"refs,omitempty"`
	Fork  bool   `json:"fork,omitempty"`
}

// Reader is one scope's pull requests in L0.
type Reader interface {
	// List returns a page of the scope's pull requests, newest first.
	List(ctx context.Context, options ListOptions) (Page, error)
	// Get returns pull request number: the held row, else the provider's read
	// of it, stored from then on. One the provider does not know is
	// collection.ErrNotFound.
	Get(ctx context.Context, number int) (PullRequest, error)
	// Track compares the scope's pull request refs with its rows now.
	Track(ctx context.Context) error
}

// Scope is scope's Reader.
func (c *Collection) Scope(scope string) Reader { return scoped{c: c, scope: scope} }

type scoped struct {
	c     *Collection
	scope string
}

func (s scoped) List(ctx context.Context, options ListOptions) (Page, error) {
	return s.c.list(ctx, s.scope, options)
}
func (s scoped) Get(ctx context.Context, number int) (PullRequest, error) {
	return s.c.get(ctx, s.scope, number)
}
func (s scoped) Track(ctx context.Context) error { return s.c.track(ctx, s.scope) }

// source is a loaded scope's repository with the name its provider gives it,
// which is what the provider reports a pull request's head repository as.
type source struct {
	*git.Repository
	Name string
}

// row is pull as scope holds it, read from src with the refs signature refs.
func row(scope string, src *source, pull git.PullRequest, refs string) PullRequest {
	head := strings.Trim(pull.HeadRepository, "/")
	return PullRequest{PullRequest: pull, Scope: scope, Refs: refs, Fork: head == "" || !strings.EqualFold(head, src.Name)}
}

// scopeState is what a scope's tracking keeps between processes. HighWater is
// the highest pull request number seen: an unheld pull request ref above it
// is a new pull request, one at or below it is history the scope does not
// keep (GitHub advertises refs/pull/<n>/head for every pull request ever).
type scopeState struct {
	Scope     string `json:"scope"`
	HighWater int    `json:"highWater"`
}

// Options configures New.
type Options struct {
	// Store is the L2 both the rows and the scopes' tracking state live in.
	Store cache.ChangeStore
	// Open resolves a scope to its repository, with the hosted Provider that
	// reads its pull requests.
	Open func(ctx context.Context, scope string) (*git.Repository, error)
	// Interval is how often a loaded scope is tracked; 0 is DefaultInterval.
	Interval time.Duration
	// OpenRefresh is how often a scope's open pull requests are re-read even
	// when no ref moved; 0 is DefaultOpenRefresh.
	OpenRefresh time.Duration
	// Live says whether Apply is being told of scope's changes as they happen, by
	// webhooks say. While it is, the scope is tracked every LiveInterval instead,
	// for what was missed. Nil is never.
	Live func(scope string) bool
	// LiveInterval is how often a live scope is tracked; 0 is DefaultLiveInterval.
	LiveInterval time.Duration
	// History is how many closed and how many merged pull requests a scope's
	// first load lists at most; 0 is DefaultHistory.
	History int
	// HistoryWindow bounds those to the ones closed within it; 0 is
	// DefaultHistoryWindow.
	HistoryWindow time.Duration
	// OnError hears what background tracking fails at.
	OnError func(error)
}

// ListOptions selects a page of one scope's pull requests, newest first.
type ListOptions struct {
	// Base is the branch the pull requests merge into; empty matches any.
	Base string
	// State is the state to list; empty lists open pull requests.
	State  git.PullRequestState
	Offset int
	// Limit bounds the page; 0 returns every match.
	Limit int
}

// Page is one page of a scope's pull requests.
type Page = collection.Page[PullRequest]

// Collection is the pull requests of every scope read through it.
type Collection struct {
	*collection.Collection[PullRequest]
	opts   Options
	states *collection.Collection[scopeState]

	base      context.Context
	stop      context.CancelFunc
	workers   sync.WaitGroup
	closeOnce sync.Once
	closeErr  error

	mu     sync.Mutex
	scopes map[string]*trackedScope
}

// trackedScope is one scope a process has loaded. opening serialises the first
// load; once it publishes src, reads never wait on it. mu serialises tracking
// and the provider reads that store rows, and guards swept and tracked.
type trackedScope struct {
	opening sync.Mutex
	src     atomic.Pointer[source]
	mu      sync.Mutex
	swept   time.Time
	tracked time.Time
}

func (t *trackedScope) source() *source { return t.src.Load() }

// since is how long ago the scope was last tracked.
func (t *trackedScope) since() time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	return time.Since(t.tracked)
}

// New opens the collection over opts.Store.
func New(ctx context.Context, opts Options) (*Collection, error) {
	switch {
	case opts.Store == nil || opts.Open == nil || opts.OnError == nil:
		return nil, errors.New("pull request collection needs Store, Open and OnError")
	case opts.Interval < 0 || opts.LiveInterval < 0 || opts.OpenRefresh < 0 || opts.History < 0 || opts.HistoryWindow < 0:
		return nil, fmt.Errorf("pull request collection: Interval %s, LiveInterval %s, OpenRefresh %s, History %d and HistoryWindow %s must not be negative",
			opts.Interval, opts.LiveInterval, opts.OpenRefresh, opts.History, opts.HistoryWindow)
	}
	opts.HistoryWindow = cmp.Or(opts.HistoryWindow, DefaultHistoryWindow)
	opts.Interval = cmp.Or(opts.Interval, DefaultInterval)
	opts.LiveInterval = cmp.Or(opts.LiveInterval, DefaultLiveInterval)
	opts.OpenRefresh = cmp.Or(opts.OpenRefresh, DefaultOpenRefresh)
	opts.History = cmp.Or(opts.History, DefaultHistory)
	rows, err := collection.New(ctx, collection.Options[PullRequest]{
		Namespace: Namespace,
		ID:        func(row PullRequest) string { return strconv.Itoa(row.Number) },
		Scope:     func(row PullRequest) string { return row.Scope },
		Store:     opts.Store,
		TTL:       recordTTL,
		Prewarm:   collection.Prewarm{All: true},
		Indexes:   indexes(),
		OnError:   opts.OnError,
	})
	if err != nil {
		return nil, fmt.Errorf("open pull request collection: %w", err)
	}
	states, err := collection.New(ctx, collection.Options[scopeState]{
		Namespace: scopesNamespace,
		ID:        func(state scopeState) string { return state.Scope },
		Store:     opts.Store,
		TTL:       recordTTL,
		OnError:   opts.OnError,
	})
	if err != nil {
		return nil, errors.Join(fmt.Errorf("open pull request scopes: %w", err), rows.Close(ctx))
	}
	base, stop := context.WithCancel(context.WithoutCancel(ctx))
	return &Collection{Collection: rows, opts: opts, states: states, base: base, stop: stop, scopes: map[string]*trackedScope{}}, nil
}

func indexes() []collection.Index[PullRequest] {
	field := func(name string, value func(PullRequest) string) collection.Index[PullRequest] {
		return collection.Index[PullRequest]{Name: name, Version: "1", Values: func(row PullRequest) []string { return []string{value(row)} }}
	}
	return []collection.Index[PullRequest]{
		field("base", func(row PullRequest) string { return row.Base }),
		field("head", func(row PullRequest) string { return row.Head }),
		field("state", func(row PullRequest) string { return string(row.State) }),
		field("author", func(row PullRequest) string { return row.Author }),
		{Name: "number", Version: "1", Sort: func(row PullRequest) float64 { return float64(row.Number) }},
	}
}

// list loads scope on its first read and returns a page of its pull
// requests, newest first.
func (c *Collection) list(ctx context.Context, scope string, options ListOptions) (Page, error) {
	if _, err := c.load(ctx, scope); err != nil {
		return Page{}, err
	}
	filters := map[string][]string{"state": {string(cmp.Or(options.State, git.PullRequestOpen))}}
	if options.Base != "" {
		filters["base"] = []string{options.Base}
	}
	page, err := c.Query(ctx, collection.Query[PullRequest]{Scopes: []string{scope}, Filters: filters, Desc: true, Offset: options.Offset, Limit: options.Limit})
	if err != nil {
		return Page{}, fmt.Errorf("list the pull requests of %s: %w", scope, err)
	}
	return page, nil
}

// Close stops tracking, then closes the collection.
func (c *Collection) Close(ctx context.Context) error {
	c.closeOnce.Do(func() {
		c.stop()
		c.workers.Wait()
		c.closeErr = errors.Join(c.states.Close(ctx), c.Collection.Close(ctx))
	})
	return c.closeErr
}

// load opens scope once per process: it warms its rows from L2, lists them
// from the provider when no process has, and starts tracking it.
func (c *Collection) load(ctx context.Context, scope string) (*trackedScope, error) {
	c.mu.Lock()
	tracked, ok := c.scopes[scope]
	if !ok {
		tracked = &trackedScope{}
		c.scopes[scope] = tracked
	}
	c.mu.Unlock()
	if tracked.source() != nil {
		return tracked, nil
	}
	tracked.opening.Lock()
	defer tracked.opening.Unlock()
	if tracked.source() != nil {
		return tracked, nil
	}
	repo, err := c.opts.Open(ctx, scope)
	if err != nil {
		return nil, fmt.Errorf("open the repository of pull request scope %s: %w", scope, err)
	}
	if repo.Provider == nil || !repo.Provider.SupportsPullRequests() {
		return nil, fmt.Errorf("pull request scope %s (%s): %w", scope, repo.URL.Redacted(), git.ErrPullRequestsUnsupported)
	}
	name := repo.URL.DisplayName()
	if reader, ok := repo.Provider.(git.RepositoryReader); ok {
		info, err := reader.Repository(ctx, repo.URL)
		if err != nil {
			return nil, fmt.Errorf("read the provider's name for pull request scope %s: %w", scope, err)
		}
		name = info.FullName
	}
	src := &source{Repository: repo, Name: strings.Trim(name, "/")}
	if err := c.Prewarm(ctx, scope); err != nil {
		return nil, fmt.Errorf("warm the pull requests of %s: %w", scope, err)
	}
	if _, found, err := c.states.Lookup(ctx, collection.Key{ID: scope}); err != nil {
		return nil, fmt.Errorf("read the tracking state of %s: %w", scope, err)
	} else if !found {
		if err := c.reconcile(ctx, scope, src); err != nil {
			return nil, err
		}
	}
	tracked.swept = time.Now()
	tracked.tracked = tracked.swept
	tracked.src.Store(src)
	c.workers.Go(func() { c.trackEvery(scope, tracked) })
	return tracked, nil
}

func (c *Collection) trackEvery(scope string, tracked *trackedScope) {
	ticker := time.NewTicker(c.opts.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-c.base.Done():
			return
		case <-ticker.C:
			if c.opts.Live != nil && c.opts.Live(scope) && tracked.since() < c.opts.LiveInterval {
				continue
			}
			if err := c.track(c.base, scope); err != nil && c.base.Err() == nil {
				c.opts.OnError(err)
			}
		}
	}
}
