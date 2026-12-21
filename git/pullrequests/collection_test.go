package pullrequests_test

import (
	"context"
	"time"

	"github.com/flanksource/clicky/cache"
	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/commons-db/git/pullrequests"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("pull request collection", func() {
	list := func(ctx context.Context, w world, options pullrequests.ListOptions) []int {
		GinkgoHelper()
		page, err := w.Collection.Scope(w.Scope).List(ctx, options)
		Expect(err).ToNot(HaveOccurred())
		return numbers(page)
	}

	It("loads a scope with one list per state, then answers from L0", func(ctx SpecContext) {
		w := newWorld(pullrequests.Options{History: 10})
		page, err := w.Collection.Scope(w.Scope).List(ctx, pullrequests.ListOptions{})
		Expect(err).ToNot(HaveOccurred())
		Expect(numbers(page)).To(Equal([]int{2}))
		Expect(page.Items[0].Refs).To(Equal(w.commits["b"] + "/" + w.commits["c"]))
		Expect(page.Items[0].Scope).To(Equal(w.Scope))
		Expect(list(ctx, w, pullrequests.ListOptions{State: git.PullRequestMerged, Base: "main"})).To(Equal([]int{1}))

		lists, gets := w.Provider.Calls()
		windowStart := BeTemporally("~", time.Now().Add(-pullrequests.DefaultHistoryWindow), time.Minute)
		Expect(lists).To(HaveExactElements(
			git.ListPullRequestsOptions{State: git.PullRequestOpen, Limit: pullrequests.AllOpen},
			And(HaveField("State", git.PullRequestClosed), HaveField("Limit", 10), HaveField("ClosedSince", windowStart)),
			And(HaveField("State", git.PullRequestMerged), HaveField("Limit", 10), HaveField("ClosedSince", windowStart)),
		))
		Expect(gets).To(BeEmpty())
	})

	It("keeps at most DefaultHistory closed pull requests from the last DefaultHistoryWindow by default", func(ctx SpecContext) {
		w := newWorld(pullrequests.Options{})
		old := w.pull(1, git.PullRequestMerged, "a")
		old.ClosedAt = time.Now().Add(-pullrequests.DefaultHistoryWindow - time.Hour)
		w.Provider.Set(old)
		Expect(list(ctx, w, pullrequests.ListOptions{State: git.PullRequestMerged})).To(BeEmpty())
		Expect(list(ctx, w, pullrequests.ListOptions{State: git.PullRequestClosed})).To(Equal([]int{3}))
		lists, _ := w.Provider.Calls()
		Expect(lists[1].Limit).To(Equal(pullrequests.DefaultHistory))
		Expect(pullrequests.DefaultHistory).To(Equal(50))
		Expect(pullrequests.DefaultHistoryWindow).To(Equal(7 * 24 * time.Hour))
	})

	It("widens the history window when configured", func(ctx SpecContext) {
		w := newWorld(pullrequests.Options{HistoryWindow: 30 * 24 * time.Hour})
		old := w.pull(1, git.PullRequestMerged, "a")
		old.ClosedAt = time.Now().Add(-10 * 24 * time.Hour)
		w.Provider.Set(old)
		Expect(list(ctx, w, pullrequests.ListOptions{State: git.PullRequestMerged})).To(Equal([]int{1}))
	})

	It("makes no provider call when no pull request ref moved", func(ctx SpecContext) {
		w := newWorld(pullrequests.Options{})
		list(ctx, w, pullrequests.ListOptions{})
		w.Provider.ResetCalls()
		Expect(w.Collection.Scope(w.Scope).Track(ctx)).To(Succeed())
		lists, gets := w.Provider.Calls()
		Expect(lists).To(BeEmpty())
		Expect(gets).To(BeEmpty())
	})

	It("re-reads only the pull request whose head moved", func(ctx SpecContext) {
		w := newWorld(pullrequests.Options{})
		list(ctx, w, pullrequests.ListOptions{})
		w.Provider.ResetCalls()
		w.SetRef("refs/pull/2/head", w.commits["c"])
		w.Provider.Set(w.pull(2, git.PullRequestOpen, "c"))
		Expect(w.Collection.Scope(w.Scope).Track(ctx)).To(Succeed())
		_, gets := w.Provider.Calls()
		Expect(gets).To(Equal([]int{2}))
		page, err := w.Collection.Scope(w.Scope).List(ctx, pullrequests.ListOptions{})
		Expect(err).ToNot(HaveOccurred())
		Expect(page.Items[0].HeadSHA).To(Equal(w.commits["c"]))
		Expect(page.Items[0].Refs).To(Equal(w.commits["c"] + "/" + w.commits["c"]))
	})

	It("moves a pull request to merged when its merge ref vanishes", func(ctx SpecContext) {
		w := newWorld(pullrequests.Options{})
		list(ctx, w, pullrequests.ListOptions{})
		w.DropRef("refs/pull/2/merge")
		w.Provider.Set(w.pull(2, git.PullRequestMerged, "b"))
		Expect(w.Collection.Scope(w.Scope).Track(ctx)).To(Succeed())
		Expect(list(ctx, w, pullrequests.ListOptions{})).To(BeEmpty())
		Expect(list(ctx, w, pullrequests.ListOptions{State: git.PullRequestMerged})).To(Equal([]int{2, 1}))
	})

	It("reads a new pull request above the high-water mark but not an old unlisted one", func(ctx SpecContext) {
		w := newWorld(pullrequests.Options{History: 1})
		list(ctx, w, pullrequests.ListOptions{})
		w.Provider.ResetCalls()
		w.SetRef("refs/pull/9/head", w.commits["c"])
		w.Provider.Set(w.pull(9, git.PullRequestOpen, "c"))
		Expect(w.Collection.Scope(w.Scope).Track(ctx)).To(Succeed())
		_, gets := w.Provider.Calls()
		Expect(gets).To(Equal([]int{9}))
		Expect(list(ctx, w, pullrequests.ListOptions{})).To(Equal([]int{9, 2}))
	})

	It("drops a pull request the provider no longer knows", func(ctx SpecContext) {
		w := newWorld(pullrequests.Options{})
		list(ctx, w, pullrequests.ListOptions{})
		w.DropRef("refs/pull/2/head")
		w.DropRef("refs/pull/2/merge")
		w.Provider.Remove(2)
		Expect(w.Collection.Scope(w.Scope).Track(ctx)).To(Succeed())
		Expect(list(ctx, w, pullrequests.ListOptions{})).To(BeEmpty())
	})

	It("sweeps open pull requests once OpenRefresh passes", func(ctx SpecContext) {
		w := newWorld(pullrequests.Options{OpenRefresh: time.Nanosecond})
		list(ctx, w, pullrequests.ListOptions{})
		w.Provider.ResetCalls()
		renamed := w.pull(2, git.PullRequestOpen, "b")
		renamed.Title = "renamed"
		w.Provider.Set(renamed)
		Expect(w.Collection.Scope(w.Scope).Track(ctx)).To(Succeed())
		_, gets := w.Provider.Calls()
		Expect(gets).To(Equal([]int{2}))
		page, err := w.Collection.Scope(w.Scope).List(ctx, pullrequests.ListOptions{})
		Expect(err).ToNot(HaveOccurred())
		Expect(page.Items[0].Title).To(Equal("renamed"))
	})

	It("does not list again after a restart over the same L2", func(ctx SpecContext) {
		w := newWorld(pullrequests.Options{})
		list(ctx, w, pullrequests.ListOptions{})
		Expect(w.Collection.Close(ctx)).To(Succeed())
		w.Provider.ResetCalls()
		w.Collection = w.Open()
		Expect(list(ctx, w, pullrequests.ListOptions{})).To(Equal([]int{2}))
		lists, gets := w.Provider.Calls()
		Expect(lists).To(BeEmpty())
		Expect(gets).To(BeEmpty())
	})

	It("refuses a repository without pull requests", func(ctx SpecContext) {
		w := newWorld(pullrequests.Options{})
		c, err := pullrequests.New(ctx, pullrequests.Options{
			Store: cache.NewMemory().(cache.ChangeStore), OnError: func(err error) { Fail(err.Error()) },
			Open: func(context.Context, string) (*git.Repository, error) {
				return git.NewRepository(git.RepositoryOptions{URL: "file://" + w.Remote})
			},
		})
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func() { Expect(c.Close(context.Background())).To(Succeed()) })
		_, err = c.Scope(w.Scope).List(ctx, pullrequests.ListOptions{})
		Expect(err).To(MatchError(git.ErrPullRequestsUnsupported))
	})

	It("refuses options without a store, an opener or an error handler", func(ctx SpecContext) {
		_, err := pullrequests.New(ctx, pullrequests.Options{})
		Expect(err).To(MatchError(ContainSubstring("Store, Open and OnError")))
	})
})
