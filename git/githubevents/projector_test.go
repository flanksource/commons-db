package githubevents_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/flanksource/clicky/cache"
	"github.com/flanksource/clicky/cache/collection"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/commons-db/git/githubevents"
)

// api is a Source whose answers a spec sets.
type api struct {
	mu    sync.Mutex
	pulls []string // the mergeability of each read in turn; the last one repeats
	reads int
	tip   string
	err   error
}

func (a *api) PullRequest(context.Context, string, int) (git.PullRequest, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.reads++
	if a.err != nil {
		return git.PullRequest{}, a.err
	}
	return git.PullRequest{Number: 5, State: git.PullRequestOpen, Title: "change", UpdatedAt: start.Add(2 * time.Second),
		Metadata: &git.PullRequestMetadata{Mergeability: a.pulls[min(a.reads, len(a.pulls))-1]}}, nil
}

func (a *api) BranchTip(context.Context, string, string) (string, bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.reads++
	return a.tip, a.tip != "", a.err
}

func (a *api) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.reads
}

var _ = Describe("the caches", func() {
	opened := func(seconds int) githubevents.Event {
		return event("pull_request", seconds, object{"action": "opened", "pull_request": pull(seconds), "repository": repository(seconds)})
	}
	openCaches := func(store cache.ChangeStore) *githubevents.Caches {
		GinkgoHelper()
		caches, err := githubevents.OpenCaches(context.Background(), githubevents.CacheOptions{Store: store, OnError: func(err error) { GinkgoLogr.Error(err, "caches") }})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(caches.Close(context.Background())).To(Succeed()) })
		return caches
	}
	run := func(options githubevents.ProjectorOptions) *githubevents.Projector {
		GinkgoHelper()
		projector, err := githubevents.NewProjector(options)
		Expect(err).NotTo(HaveOccurred())
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); projector.Run(ctx) }()
		DeferCleanup(func() { cancel(); <-done })
		return projector
	}
	pullRow := func(caches *githubevents.Caches) func() (git.PullRequest, error) {
		return func() (git.PullRequest, error) {
			row, err := caches.PullRequests.Get(context.Background(), collection.Key{Scope: account, ID: "1/5"})
			return row.Value, err
		}
	}

	It("follow the log", func(ctx SpecContext) {
		stored, caches := newLog(), openCaches(nil)
		Expect(stored.Append(ctx, account, []githubevents.Event{opened(1), event("push", 1, push(1, zero, sha("a")))})).To(Succeed())
		told := make(chan string, 10)
		projector := run(githubevents.ProjectorOptions{Feed: stored, Caches: caches, PullRequest: func(_ context.Context, repository githubevents.Repository, pull git.PullRequest) error {
			told <- repository.FullName + " " + pull.Title
			return nil
		}})
		Eventually(func() bool { return projector.Live(account) }).Should(BeTrue())
		Expect(pullRow(caches)()).To(HaveField("Title", "change"))
		branches, err := caches.Branches.Query(ctx, collection.Query[githubevents.Row[githubevents.Branch]]{Scopes: []string{account}, Filters: map[string][]string{"repository": {"1"}}})
		Expect(err).NotTo(HaveOccurred())
		Expect(branches.Items).To(HaveExactElements(HaveField("Value.SHA", sha("a"))))
		Expect(told).To(BeEmpty(), "what it caught up with is not news")

		edited := event("pull_request", 3, object{"action": "edited", "pull_request": pull(3, object{"title": "better"}), "repository": repository(3)})
		Expect(stored.Append(ctx, account, []githubevents.Event{edited, event("push", 4, push(4, sha("a"), zero))})).To(Succeed())
		Eventually(pullRow(caches)).Should(HaveField("Title", "better"))
		Eventually(told).Should(Receive(Equal("acme/rules better")))
		Eventually(func() error {
			_, err := caches.Branches.Get(ctx, collection.Key{Scope: account, ID: "1/feature"})
			return err
		}).Should(MatchError(collection.ErrNotFound))
	})

	It("tell of history and live events in order, once the caches show them", func(ctx SpecContext) {
		stored := newLog()
		Expect(stored.Append(ctx, account, []githubevents.Event{event("push", 1, push(1, zero, sha("a"))), event("issues", 2, object{"action": "opened", "repository": repository(2)})})).To(Succeed())
		caches := openCaches(nil)
		type heard struct {
			Name, Branch string
		}
		calls := make(chan []heard, 10)
		run(githubevents.ProjectorOptions{Feed: stored, Caches: caches, Discover: 5 * time.Millisecond, Applied: func(stream string, events []githubevents.Applied, current bool) {
			defer GinkgoRecover()
			if len(events) == 0 || !current {
				return
			}
			var out []heard
			for _, applied := range events {
				h := heard{Name: applied.Event.Name}
				for _, entity := range applied.Changed {
					if entity.Branch != nil {
						h.Branch = entity.Branch.SHA
						Expect(caches.Branches.Get(context.Background(), collection.Key{Scope: stream, ID: entity.ID})).To(HaveField("Value.SHA", entity.Branch.SHA))
					}
				}
				out = append(out, h)
			}
			calls <- out
		}})
		Eventually(calls).Should(Receive(Equal([]heard{{"push", sha("a")}, {"issues", ""}})))
		Expect(stored.Append(ctx, account, []githubevents.Event{event("push", 3, push(3, sha("a"), sha("b")))})).To(Succeed())
		Eventually(calls).Should(Receive(Equal([]heard{{"push", sha("b")}})))
	})

	It("hide a repository the App lost, and show it again", func(ctx SpecContext) {
		stored, caches := newLog(), openCaches(nil)
		grants := func(seconds int, field string) githubevents.Event {
			return event("installation_repositories", seconds, object{"repository": nil, field: []object{{"id": 1, "full_name": "acme/rules"}},
				"installation": object{"id": 42, "account": object{"id": 7, "login": "acme"}, "updated_at": at(0)}})
		}
		Expect(stored.Append(ctx, account, []githubevents.Event{opened(1)})).To(Succeed())
		run(githubevents.ProjectorOptions{Feed: stored, Caches: caches})
		Eventually(pullRow(caches)).Should(HaveField("Number", 5))
		Expect(stored.Append(ctx, account, []githubevents.Event{grants(5, "repositories_removed")})).To(Succeed())
		Eventually(func() error { _, err := pullRow(caches)(); return err }).Should(MatchError(collection.ErrNotFound))
		Expect(stored.Append(ctx, account, []githubevents.Event{grants(6, "repositories_added")})).To(Succeed())
		Eventually(pullRow(caches)).Should(HaveField("Number", 5))
	})

	It("drop rows that an earlier process left in a shared store", func(ctx SpecContext) {
		store := cache.NewMemory().(cache.ChangeStore)
		earlier := openCaches(store)
		Expect(earlier.PullRequests.Put(ctx, githubevents.Row[git.PullRequest]{Account: account, ID: "1/99", RepositoryID: 1, Value: git.PullRequest{Number: 99}})).To(Succeed())
		stored, caches := newLog(), openCaches(store)
		Expect(stored.Append(ctx, account, []githubevents.Event{opened(1)})).To(Succeed())
		projector := run(githubevents.ProjectorOptions{Feed: stored, Caches: caches})
		Eventually(func() bool { return projector.Live(account) }).Should(BeTrue())
		page, err := caches.PullRequests.Query(ctx, collection.Query[githubevents.Row[git.PullRequest]]{Scopes: []string{account}})
		Expect(err).NotTo(HaveOccurred())
		Expect(page.Items).To(HaveExactElements(HaveField("ID", "1/5")))
	})

	It("are not live once the log cannot be read", func(ctx SpecContext) {
		var now atomic.Int64
		now.Store(start.UnixNano())
		stored, caches := newLog(), openCaches(nil)
		Expect(stored.Append(ctx, account, []githubevents.Event{opened(1)})).To(Succeed())
		projector, err := githubevents.NewProjector(githubevents.ProjectorOptions{Feed: stored, Caches: caches, Lag: time.Minute, Now: func() time.Time { return time.Unix(0, now.Load()) }})
		Expect(err).NotTo(HaveOccurred())
		running, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); projector.Run(running) }()
		Eventually(func() bool { return projector.Live(account) }).Should(BeTrue())
		cancel()
		<-done
		now.Add(int64(2 * time.Minute))
		Expect(projector.Live(account)).To(BeFalse())
	})

	Describe("reading what events leave open", func() {
		reconciled := func(source *api, elected bool, events ...githubevents.Event) (*log, *githubevents.Caches) {
			GinkgoHelper()
			stored, caches := newLog(), openCaches(nil)
			Expect(stored.Append(context.Background(), account, events)).To(Succeed())
			reconciler, err := githubevents.NewReconciler(githubevents.ReconcilerOptions{Source: source, Log: stored, Elected: func() bool { return elected }, Delay: 5 * time.Millisecond})
			Expect(err).NotTo(HaveOccurred())
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() { defer close(done); reconciler.Run(ctx) }()
			DeferCleanup(func() { cancel(); <-done })
			run(githubevents.ProjectorOptions{Feed: stored, Caches: caches, Reconciler: reconciler})
			return stored, caches
		}

		It("asks until GitHub knows whether a pull request can be merged, and logs the answer once", func() {
			source := &api{pulls: []string{"checking", "checking", "mergeable"}}
			stored, caches := reconciled(source, true, opened(1), opened(2))
			Eventually(pullRow(caches)).Should(HaveField("Metadata.Mergeability", "mergeable"))
			Consistently(source.count, 100*time.Millisecond).Should(Equal(3))
			Expect(stored.of(account)).To(HaveLen(3))
			Expect(fold(stored.of(account)...).Entities["pull_request/1/5"].PullRequest.Metadata.Mergeability).To(Equal("mergeable"))
		})

		It("gives up on an API that keeps failing", func() {
			source := &api{err: errors.New("502 bad gateway")}
			stored, _ := reconciled(source, true, opened(1))
			Eventually(source.count).Should(Equal(5))
			Consistently(source.count, 100*time.Millisecond).Should(Equal(5))
			Expect(stored.of(account)).To(HaveLen(1))
		})

		It("reads the tip of a branch the pushes do not tell", func(ctx SpecContext) {
			_, caches := reconciled(&api{tip: sha("c")}, true, event("push", 1, push(1, sha("a"), sha("b"))), event("push", 1, push(1, sha("b"), sha("a"))))
			Eventually(func() (githubevents.Row[githubevents.Branch], error) {
				return caches.Branches.Get(ctx, collection.Key{Scope: account, ID: "1/feature"})
			}).Should(HaveField("Value.SHA", sha("c")))
		})

		It("leaves it to the elected node", func() {
			source := &api{pulls: []string{"mergeable"}}
			reconciled(source, false, opened(1))
			Consistently(source.count, 100*time.Millisecond).Should(BeZero())
		})
	})
})
