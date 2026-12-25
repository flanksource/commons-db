package browse

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/commons-db/models"
)

type countingProvider struct {
	git.Provider
	calls atomic.Int32
}

func (p *countingProvider) ListRepositories(context.Context, git.ListRepositoriesOptions) ([]git.RepositoryInfo, error) {
	p.calls.Add(1)
	return []git.RepositoryInfo{{Name: "rules", FullName: "infrastructure/rules"}}, nil
}

var _ = Describe("CatalogCache", func() {
	const fresh = time.Minute
	var (
		cache *CatalogCache
		now   time.Time
		mu    sync.Mutex
		calls *atomic.Int32 // of one spec: a refresh can outlive the spec that started it
	)
	outage := errors.New("Request failed with status code 502")
	list := func(names ...string) []git.RepositoryInfo {
		out := make([]git.RepositoryInfo, len(names))
		for i, name := range names {
			out[i] = git.RepositoryInfo{Name: name, FullName: "infrastructure/" + name}
		}
		return out
	}
	loader := func(repositories []git.RepositoryInfo, err error) func(context.Context) ([]git.RepositoryInfo, error) {
		calls := calls
		return func(context.Context) ([]git.RepositoryInfo, error) {
			calls.Add(1)
			return repositories, err
		}
	}
	loads := func() int { return int(calls.Load()) }
	BeforeEach(func() {
		mu.Lock()
		defer mu.Unlock()
		now, calls = time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC), new(atomic.Int32)
		cache = NewCatalogCache(fresh)
		cache.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	})
	advance := func(by time.Duration) { mu.Lock(); now = now.Add(by); mu.Unlock() }
	ctx := context.Background()

	It("returns a fresh list without loading it again", func() {
		Expect(cache.get(ctx, "azure", loader(list("rules"), nil))).To(Equal(list("rules")))
		advance(fresh / 2)
		Expect(cache.get(ctx, "azure", loader(nil, outage))).To(Equal(list("rules")))
		Expect(loads()).To(Equal(1))
	})

	It("serves a stale list at once and replaces it in the background", func() {
		Expect(cache.get(ctx, "azure", loader(list("rules"), nil))).To(Equal(list("rules")))
		advance(fresh)
		Expect(cache.get(ctx, "azure", loader(list("rules", "infrastructure"), nil))).To(Equal(list("rules")))
		Eventually(func() ([]git.RepositoryInfo, error) { return cache.get(ctx, "azure", loader(nil, outage)) }).Should(Equal(list("rules", "infrastructure")))
		Expect(loads()).To(Equal(2))
	})

	It("keeps serving the last list when a refresh fails, and refreshes again on a later read", func() {
		Expect(cache.get(ctx, "azure", loader(list("rules"), nil))).To(Equal(list("rules")))
		advance(fresh)
		Expect(cache.get(ctx, "azure", loader(nil, outage))).To(Equal(list("rules")))
		Eventually(loads).Should(Equal(2))
		Eventually(func() int {
			stale, err := cache.get(ctx, "azure", loader(nil, outage))
			Expect(err).NotTo(HaveOccurred())
			Expect(stale).To(Equal(list("rules")))
			return loads()
		}).Should(BeNumerically(">=", 3))
	})

	It("does not share a catalog between principals with different client scopes", func() {
		provider := &countingProvider{}
		client := &git.Client{Type: models.ConnectionTypeAzureDevops, Provider: provider}
		service := func(scope string) *Service {
			svc, err := New(Options{
				Client:      func(context.Context, string) (*git.Client, models.Connection, error) { return client, models.Connection{}, nil },
				ClientScope: func(context.Context) (string, error) { return scope, nil },
				Cache:       &git.Cache{Root: GinkgoT().TempDir()},
				Catalogs:    cache,
			})
			Expect(err).NotTo(HaveOccurred())
			return svc
		}
		for _, scope := range []string{"alice", "bob", "alice"} {
			_, err := service(scope).repositories(ctx, "azure", client)
			Expect(err).NotTo(HaveOccurred())
		}
		Expect(provider.calls.Load()).To(BeEquivalentTo(2))
	})

	It("returns the first load's failure without keeping it, so the next read loads again", func() {
		_, err := cache.get(ctx, "azure", loader(nil, outage))
		Expect(err).To(MatchError(outage))
		Expect(cache.get(ctx, "azure", loader(list("rules"), nil))).To(Equal(list("rules")))
		Expect(loads()).To(Equal(2))
	})

	It("is shared by Services built per request", func() {
		shared := NewCatalogCache(fresh)
		first, err := New(Options{Client: func(context.Context, string) (*git.Client, models.Connection, error) { return nil, models.Connection{}, nil }, Cache: &git.Cache{Root: GinkgoT().TempDir()}, Catalogs: shared})
		Expect(err).NotTo(HaveOccurred())
		second, err := New(Options{Client: first.options.Client, Cache: first.options.Cache, Catalogs: shared})
		Expect(err).NotTo(HaveOccurred())
		Expect(first.catalogs).To(BeIdenticalTo(second.catalogs))
	})
})
