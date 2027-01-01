package githubevents_test

import (
	"context"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"sync/atomic"
	"time"

	"github.com/flanksource/clicky/cache/collection"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/commons-db/git/githubevents"
	sqlitedb "github.com/flanksource/commons-db/sqlite"
)

// hosted is a Lister over what a spec says GitHub has. It records the reads.
type hosted struct {
	repositories []git.RepositoryInfo
	pulls        map[int]git.PullRequest
	tips         map[string]string
	err          error
	listed, got  []string
}

func (h *hosted) Repositories(context.Context) ([]git.RepositoryInfo, error) {
	return h.repositories, h.err
}

func (h *hosted) OpenPullRequests(_ context.Context, repository string) ([]git.PullRequest, error) {
	h.listed = append(h.listed, repository)
	var out []git.PullRequest
	for _, pull := range h.pulls {
		if pull.State == git.PullRequestOpen {
			out = append(out, pull)
		}
	}
	return out, h.err
}

func (h *hosted) Branches(context.Context, string) (map[string]string, error) {
	return maps.Clone(h.tips), h.err
}

func (h *hosted) PullRequest(_ context.Context, repository string, number int) (git.PullRequest, error) {
	h.got = append(h.got, repository)
	pull, ok := h.pulls[number]
	if !ok {
		return pull, &git.APIError{StatusCode: 404}
	}
	return pull, nil
}

func (h *hosted) BranchTip(_ context.Context, _, branch string) (string, bool, error) {
	sha, ok := h.tips[branch]
	return sha, ok, nil
}

var _ = Describe("caches kept in sqlite", func() {
	var (
		database *sqlitedb.DB
		stored   *log
		elapsed  atomic.Int64
		live     func(string) bool
	)
	now := func() time.Time { return start.Add(time.Duration(elapsed.Load())) }
	// advance moves the clock, and waits for the projector to have read the log since.
	advance := func(d time.Duration) {
		GinkgoHelper()
		elapsed.Add(int64(d))
		Eventually(func() bool { return live(account) }).Should(BeTrue())
	}
	rules := git.RepositoryInfo{ID: "1", FullName: "acme/rules", Namespace: "acme", NamespaceID: "7", DefaultBranch: "main", UpdatedAt: start}
	open := func(number, seconds int) git.PullRequest {
		return git.PullRequest{Number: number, State: git.PullRequestOpen, Title: "change", UpdatedAt: start.Add(time.Duration(seconds) * time.Second)}
	}
	BeforeEach(func() {
		var err error
		database, err = sqlitedb.Open(sqlitedb.Options{Path: filepath.Join(GinkgoT().TempDir(), "github.sqlite")})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(database.Close)
		stored = newLog()
		elapsed.Store(int64(time.Minute))
	})
	openCaches := func() *githubevents.Caches {
		GinkgoHelper()
		caches, err := githubevents.OpenCaches(context.Background(), githubevents.CacheOptions{Database: database, OnError: func(err error) { GinkgoLogr.Error(err, "caches") }})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(caches.Close(context.Background())).To(Succeed()) })
		return caches
	}
	// process is a node's caches, projected until stop.
	process := func(source githubevents.Lister) (caches *githubevents.Caches, refresher *githubevents.Refresher, stop func()) {
		GinkgoHelper()
		caches = openCaches()
		projector, err := githubevents.NewProjector(githubevents.ProjectorOptions{Feed: stored, Caches: caches, Discover: 5 * time.Millisecond, Now: now})
		Expect(err).NotTo(HaveOccurred())
		live = projector.Live
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); projector.Run(ctx) }()
		stop = func() { cancel(); <-done }
		DeferCleanup(stop)
		refresher, err = githubevents.NewRefresher(githubevents.RefresherOptions{Lister: source, Caches: caches, Log: stored, Live: projector.Live,
			Elected: func() bool { return true }, Now: now})
		Expect(err).NotTo(HaveOccurred())
		if len(stored.of(account)) > 0 {
			Eventually(func() bool { return projector.Live(account) }).Should(BeTrue())
		}
		return caches, refresher, stop
	}
	pulls := func(caches *githubevents.Caches) func() map[int]git.PullRequestState {
		return func() map[int]git.PullRequestState {
			page, err := caches.PullRequests.Query(context.Background(), collection.Query[githubevents.Row[git.PullRequest]]{Scopes: []string{account}})
			Expect(err).NotTo(HaveOccurred())
			out := map[int]git.PullRequestState{}
			for _, row := range page.Items {
				out[row.Value.Number] = row.Value.State
			}
			return out
		}
	}
	branches := func(caches *githubevents.Caches) func() map[string]string {
		return func() map[string]string {
			page, err := caches.Branches.Query(context.Background(), collection.Query[githubevents.Row[githubevents.Branch]]{Scopes: []string{account}})
			Expect(err).NotTo(HaveOccurred())
			out := map[string]string{}
			for _, row := range page.Items {
				out[row.Value.Name] = row.Value.SHA
			}
			return out
		}
	}

	It("serve the rows of the last process before the log can be read", func(ctx SpecContext) {
		merged := event("pull_request", 2, object{"pull_request": pull(2, object{"number": 6, "state": "closed", "merged_at": at(2), "closed_at": at(2)}), "repository": repository(2)})
		opened := event("pull_request", 2, object{"pull_request": pull(2), "repository": repository(2)})
		Expect(stored.Append(ctx, account, []githubevents.Event{opened, merged, event("push", 2, push(2, zero, sha("a")))})).To(Succeed())
		caches, _, stop := process(&hosted{})
		expected := map[int]git.PullRequestState{5: git.PullRequestOpen, 6: git.PullRequestMerged}
		Eventually(pulls(caches)).Should(Equal(expected))
		before, err := caches.PullRequests.Get(ctx, collection.Key{Scope: account, ID: "1/5"})
		Expect(err).NotTo(HaveOccurred())
		stop()

		again := openCaches()
		Expect(pulls(again)()).To(Equal(expected))
		Expect(branches(again)()).To(Equal(map[string]string{"feature": sha("a")}))
		Expect(again.PullRequests.Get(ctx, collection.Key{Scope: account, ID: "1/5"})).To(Equal(before))
		rows, err := again.Repositories.Query(ctx, collection.Query[githubevents.Row[githubevents.Repository]]{})
		Expect(err).NotTo(HaveOccurred())
		Expect(rows.Items).To(HaveExactElements(HaveField("Value.FullName", "acme/rules")))
	})

	It("forget rows that were deleted while the process was down", func(ctx SpecContext) {
		Expect(stored.Append(ctx, account, []githubevents.Event{event("push", 1, push(1, zero, sha("a")))})).To(Succeed())
		caches, _, stop := process(&hosted{})
		Eventually(branches(caches)).Should(HaveLen(1))
		stop()
		Expect(stored.Append(ctx, account, []githubevents.Event{event("push", 2, push(2, sha("a"), zero))})).To(Succeed())
		caches, _, stop = process(&hosted{})
		Expect(branches(caches)()).To(BeEmpty())
		stop()
		Expect(branches(openCaches())()).To(BeEmpty())
	})

	It("fill with repositories that had no event", func(ctx SpecContext) {
		source := &hosted{repositories: []git.RepositoryInfo{rules}, pulls: map[int]git.PullRequest{5: open(5, 1)}, tips: map[string]string{"main": sha("a")}}
		caches, refresher, _ := process(source)
		Expect(refresher.Pass(ctx)).To(Succeed())
		Eventually(func() error {
			_, err := caches.Repositories.Get(ctx, collection.Key{Scope: account, ID: "1"})
			return err
		}).Should(Succeed())
		Expect(caches.Accounts.Get(ctx, collection.Key{Scope: account, ID: "7"})).To(HaveField("Value.Login", "acme"))
		Expect(refresher.Pass(ctx)).To(Succeed())
		Eventually(pulls(caches)).Should(Equal(map[int]git.PullRequestState{5: git.PullRequestOpen}))
		Eventually(branches(caches)).Should(Equal(map[string]string{"main": sha("a")}))
		Expect(fold(stored.of(account)...).Entities).To(HaveLen(4), "the log has it all, for the other nodes")
	})

	Describe("refreshing", func() {
		var (
			source    *hosted
			caches    *githubevents.Caches
			refresher *githubevents.Refresher
			stop      func()
		)
		settled := func() { Eventually(pulls(caches)).Should(HaveLen(len(source.pulls))) }
		BeforeEach(func(ctx SpecContext) {
			closed := open(6, 1)
			closed.State, closed.ClosedAt = git.PullRequestClosed, closed.UpdatedAt
			source = &hosted{repositories: []git.RepositoryInfo{rules}, pulls: map[int]git.PullRequest{5: open(5, 1), 6: closed}, tips: map[string]string{"main": sha("a"), "feature": sha("b")}}
			Expect(stored.Append(ctx, account, []githubevents.Event{
				event("push", 1, object{"ref": "refs/heads/main", "before": zero, "after": sha("a"), "repository": repository(1)}), event("push", 1, push(1, zero, sha("b"))),
				event("pull_request", 1, object{"pull_request": pull(1), "repository": repository(1)}),
				event("pull_request", 1, object{"pull_request": pull(1, object{"number": 6, "state": "closed", "closed_at": at(1)}), "repository": repository(1)})})).To(Succeed())
			caches, refresher, stop = process(source)
			settled()
		})

		It("finds what closed, moved and went while no webhook came, and reads nothing that is final", func(ctx SpecContext) {
			merged := open(5, 30)
			merged.State = git.PullRequestMerged
			source.pulls[5], source.pulls[7] = merged, open(7, 20)
			source.tips = map[string]string{"main": sha("c")}
			Expect(refresher.Pass(ctx)).To(Succeed())
			Eventually(pulls(caches)).Should(Equal(map[int]git.PullRequestState{5: git.PullRequestMerged, 6: git.PullRequestClosed, 7: git.PullRequestOpen}))
			Eventually(branches(caches)).Should(Equal(map[string]string{"main": sha("c")}))
			Expect(source.got).To(HaveLen(1), "only the one that was open and is no longer listed")

			advance(16 * time.Minute)
			Expect(refresher.Pass(ctx)).To(Succeed())
			Expect(source.got).To(HaveLen(1))
		})

		It("logs nothing when nothing changed", func(ctx SpecContext) {
			Expect(refresher.Pass(ctx)).To(Succeed())
			Expect(source.listed).To(HaveLen(1))
			count := len(stored.of(account))
			advance(16 * time.Minute)
			Expect(refresher.Pass(ctx)).To(Succeed())
			Expect(source.listed).To(HaveLen(2))
			Expect(stored.of(account)).To(HaveLen(count))
		})

		It("reads a recent repository every 15 minutes and a quiet one once a day", func(ctx SpecContext) {
			reads := func(after time.Duration) int {
				advance(after)
				before := len(source.listed)
				Expect(refresher.Pass(ctx)).To(Succeed())
				return len(source.listed) - before
			}
			Expect([]int{reads(0), reads(14 * time.Minute), reads(time.Minute)}).To(Equal([]int{1, 0, 1}))
			Expect([]int{reads(20 * 24 * time.Hour), reads(time.Hour), reads(23 * time.Hour)}).To(Equal([]int{1, 0, 1}))
		})

		It("remembers across a restart what it read", func(ctx SpecContext) {
			Expect(refresher.Pass(ctx)).To(Succeed())
			stop()
			_, refresher, _ = process(source)
			Expect(refresher.Pass(ctx)).To(Succeed())
			Expect(source.listed).To(HaveLen(1))
		})

		It("leaves an archived repository alone once it has read it", func(ctx SpecContext) {
			source.repositories[0].Archived = true
			Expect(refresher.Pass(ctx)).To(Succeed())
			Eventually(func() (githubevents.Row[githubevents.Repository], error) {
				return caches.Repositories.Get(ctx, collection.Key{Scope: account, ID: "1"})
			}).Should(HaveField("Value.Archived", true))
			advance(48 * time.Hour)
			Expect(refresher.Pass(ctx)).To(Succeed())
			Expect(source.listed).To(HaveLen(1))
		})

		It("keeps every row when GitHub fails, and waits before it asks again", func(ctx SpecContext) {
			source.err = errors.New("502 bad gateway")
			Expect(refresher.Pass(ctx)).To(MatchError(ContainSubstring("502")))
			Expect(refresher.Pass(ctx)).To(MatchError(ContainSubstring("list the repositories")))
			Expect(source.listed).To(HaveLen(1))
			Expect(pulls(caches)()).To(HaveLen(2))
			Expect(slices.Collect(maps.Keys(branches(caches)()))).To(HaveLen(2))
			source.err = nil
			advance(5 * time.Minute)
			Expect(refresher.Pass(ctx)).To(Succeed())
			Expect(source.listed).To(HaveLen(2))
		})
	})
})
