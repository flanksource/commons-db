package pullrequests_test

import (
	"sync/atomic"
	"time"

	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/commons-db/git/pullrequests"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("a scope told of changes", func() {
	It("applies a newer pull request without a provider call, and not an older one", func(ctx SpecContext) {
		w := newWorld(pullrequests.Options{})
		client := w.Client(ctx)
		w.Provider.ResetCalls()
		updated := w.pull(2, git.PullRequestOpen, "b")
		updated.Title, updated.UpdatedAt = "newer", time.Now()
		Expect(w.Collection.Apply(ctx, w.Scope, updated)).To(Succeed())
		older := updated
		older.Title, older.UpdatedAt = "older", updated.UpdatedAt.Add(-time.Minute)
		Expect(w.Collection.Apply(ctx, w.Scope, older)).To(Succeed())
		row, err := client.Get(ctx, 2)
		Expect(err).NotTo(HaveOccurred())
		Expect(row.Title).To(Equal("newer"))
		Expect(row.Refs).To(Equal(w.commits["b"] + "/" + w.commits["c"]))
		lists, gets := w.Provider.Calls()
		Expect(lists).To(BeEmpty())
		Expect(gets).To(BeEmpty())
	})

	It("ignores a scope nothing has read", func(ctx SpecContext) {
		w := newWorld(pullrequests.Options{})
		Expect(w.Collection.Apply(ctx, w.Scope, w.pull(2, git.PullRequestOpen, "b"))).To(Succeed())
		Expect(w.Collection.Invalidate(ctx, w.Scope, 2)).To(Succeed())
		lists, gets := w.Provider.Calls()
		Expect(lists).To(BeEmpty())
		Expect(gets).To(BeEmpty())
	})

	It("reads an invalidated pull request again, and drops one that is gone", func(ctx SpecContext) {
		w := newWorld(pullrequests.Options{})
		client := w.Client(ctx)
		changed := w.pull(2, git.PullRequestOpen, "b")
		changed.Title = "changed"
		w.Provider.Set(changed)
		Expect(w.Collection.Invalidate(ctx, w.Scope, 2)).To(Succeed())
		Expect(client.Get(ctx, 2)).To(HaveField("Title", "changed"))
		w.Provider.Remove(2)
		Expect(w.Collection.Invalidate(ctx, w.Scope, 2)).To(Succeed())
		page, err := client.List(ctx, pullrequests.ListOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(page.Items).To(BeEmpty())
	})

	It("is polled only every LiveInterval while it is live", func(ctx SpecContext) {
		var live atomic.Bool
		live.Store(true)
		w := newWorld(pullrequests.Options{Interval: 20 * time.Millisecond, Live: func(string) bool { return live.Load() }})
		client := w.Client(ctx)
		w.Provider.ResetCalls()
		w.SetRef("refs/pull/2/head", w.commits["c"])
		w.Provider.Set(w.pull(2, git.PullRequestOpen, "c"))
		head := func() string {
			row, err := client.Get(ctx, 2)
			Expect(err).NotTo(HaveOccurred())
			return row.HeadSHA
		}
		Consistently(head, 300*time.Millisecond).Should(Equal(w.commits["b"]))
		live.Store(false)
		Eventually(head, 10*time.Second).Should(Equal(w.commits["c"]))
	})
})
