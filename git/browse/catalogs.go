package browse

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/flanksource/commons/logger"

	"github.com/flanksource/commons-db/git"
)

// catalogRefreshTimeout bounds a background refresh, which outlives the request that started it.
const catalogRefreshTimeout = 2 * time.Minute

// CatalogCache serves each connection's repository list stale-while-revalidate. A list younger than Fresh is
// returned as is; an older one is returned at once while one background load replaces it. A refresh that fails
// keeps the list it would have replaced and logs why, so a provider outage (an Azure DevOps 502) never reaches a
// reader once the list has loaded. Only the first load of a key is waited for, and its failure is returned and not
// kept. Share one CatalogCache across Services (Options.Catalogs) for it to outlive a request.
type CatalogCache struct {
	fresh   time.Duration
	now     func() time.Time
	mu      sync.Mutex
	entries map[string]*catalogEntry
}

type catalogEntry struct {
	repositories []git.RepositoryInfo
	loaded       time.Time
	// loading is closed when the running load ends; nil while none runs.
	loading chan struct{}
	// err is the failure of the first load, for the readers that joined it.
	err error
}

// NewCatalogCache returns a cache whose lists are fresh for fresh; it must be positive.
func NewCatalogCache(fresh time.Duration) *CatalogCache {
	if fresh <= 0 {
		panic("browse.NewCatalogCache: fresh must be positive")
	}
	return &CatalogCache{fresh: fresh, now: time.Now, entries: map[string]*catalogEntry{}}
}

// get returns key's list, loading it with load on a miss and refreshing a stale one in the background.
func (c *CatalogCache) get(ctx context.Context, key string, load func(context.Context) ([]git.RepositoryInfo, error)) ([]git.RepositoryInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	entry := c.entries[key]
	if entry != nil && !entry.loaded.IsZero() {
		if c.now().Sub(entry.loaded) >= c.fresh && entry.loading == nil {
			c.refresh(ctx, key, entry, load)
		}
		repositories := slices.Clone(entry.repositories)
		c.mu.Unlock()
		return repositories, nil
	}
	if entry != nil && entry.loading != nil {
		wait := entry.loading
		c.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		c.mu.Lock()
		repositories, err := slices.Clone(entry.repositories), entry.err
		c.mu.Unlock()
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return c.get(ctx, key, load)
		}
		return repositories, err
	}
	entry = &catalogEntry{loading: make(chan struct{})}
	c.entries[key] = entry
	c.mu.Unlock()
	repositories, err := load(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	entry.err = err
	if err == nil {
		entry.repositories, entry.loaded = repositories, c.now()
	} else if c.entries[key] == entry {
		delete(c.entries, key)
	}
	close(entry.loading)
	entry.loading = nil
	return slices.Clone(repositories), err
}

// refresh replaces entry's list in the background; c.mu must be held.
func (c *CatalogCache) refresh(ctx context.Context, key string, entry *catalogEntry, load func(context.Context) ([]git.RepositoryInfo, error)) {
	done := make(chan struct{})
	entry.loading = done
	go func() {
		refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), catalogRefreshTimeout)
		defer cancel()
		repositories, err := load(refreshCtx)
		c.mu.Lock()
		defer c.mu.Unlock()
		if err == nil {
			entry.repositories, entry.loaded = repositories, c.now()
		} else {
			logger.Warnf("git repositories %s: refresh failed, serving the list loaded at %s: %v", key, entry.loaded.Format(time.RFC3339), err)
		}
		entry.loading = nil
		close(done)
	}()
}
