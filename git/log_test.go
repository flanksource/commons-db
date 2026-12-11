package git_test

import (
	"github.com/flanksource/commons-db/git"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Cache.Log and Cache.Compare", func() {
	var (
		fixture bareRepo
		cache   *git.Cache
		repo    *git.Repository
	)
	BeforeEach(func() {
		fixture = newBareRepo("rules")
		cache = &git.Cache{Root: GinkgoT().TempDir()}
		repo = newRepository(fixture.FileURL(), git.Auth{})
	})

	summary := func(commits []git.Commit) []git.Commit {
		out := make([]git.Commit, len(commits))
		for i, commit := range commits {
			Expect(commit.ShortSHA).ToNot(BeEmpty())
			Expect(commit.SHA).To(HavePrefix(commit.ShortSHA))
			Expect(commit.Date.IsZero()).To(BeFalse())
			out[i] = git.Commit{SHA: commit.SHA, Subject: commit.Subject, Body: commit.Body,
				Author: commit.Author, Parents: commit.Parents, Files: commit.Files}
		}
		return out
	}

	It("lists the commits on head not on base oldest first, with files and merge parents", func(ctx SpecContext) {
		side := fixture.commitOn(fixtureCommit{Branch: "side", From: fixture.Main, Path: "side.txt", Content: "side\n", Message: "side work\n\nwhy it matters"})
		merge := fixture.mergeInto("feature", "side")
		author := git.Signature{Name: "Fixture", Email: "fixture@example.org"}

		commits, err := cache.Log(ctx, repo, git.LogOptions{Base: "main", Head: "feature"})
		Expect(err).ToNot(HaveOccurred())
		Expect(summary(commits)).To(Equal([]git.Commit{
			{SHA: fixture.Feature, Subject: "feature", Author: author, Parents: []string{fixture.Main}, Files: []string{"feature.txt"}},
			{SHA: side, Subject: "side work", Body: "why it matters", Author: author, Parents: []string{fixture.Main}, Files: []string{"side.txt"}},
			{SHA: merge, Subject: "merge side", Author: author, Parents: []string{fixture.Feature, side}},
		}))
	})

	It("omits a head commit whose patch is already on base, as a cherry-pick put it there", func(ctx SpecContext) {
		gitFixture(fixture.work(), "checkout", "-q", "main")
		gitFixture(fixture.work(), "cherry-pick", fixture.Feature)
		gitFixture(fixture.work(), "push", "-q", fixture.Path, "main")
		later := fixture.commitOn(fixtureCommit{Branch: "feature", Path: "later.txt", Content: "later\n", Message: "later"})

		commits, err := cache.Log(ctx, repo, git.LogOptions{Base: "main", Head: "feature"})
		Expect(err).ToNot(HaveOccurred())
		Expect(summary(commits)).To(Equal([]git.Commit{{SHA: later, Subject: "later",
			Author: git.Signature{Name: "Fixture", Email: "fixture@example.org"}, Parents: []string{fixture.Feature}, Files: []string{"later.txt"}}}))
	})

	It("keeps the newest Limit commits and filters by path", func(ctx SpecContext) {
		second := fixture.commitOn(fixtureCommit{Branch: "feature", Path: "other.txt", Content: "x\n", Message: "other"})
		third := fixture.commitOn(fixtureCommit{Branch: "feature", Path: "feature.txt", Content: "changed\n", Message: "feature again"})

		limited, err := cache.Log(ctx, repo, git.LogOptions{Base: "main", Head: "feature", Limit: 2})
		Expect(err).ToNot(HaveOccurred())
		Expect([]string{limited[0].SHA, limited[1].SHA}).To(Equal([]string{second, third}))

		scoped, err := cache.Log(ctx, repo, git.LogOptions{Base: "main", Head: "feature", Paths: []string{"feature.txt"}})
		Expect(err).ToNot(HaveOccurred())
		Expect([]string{scoped[0].SHA, scoped[1].SHA}).To(Equal([]string{fixture.Feature, third}))
		Expect(scoped).To(HaveLen(2))
	})

	It("resolves a range after a checkout and sees a base that advanced since the last fetch", func(ctx SpecContext) {
		checkout, err := cache.Checkout(ctx, repo, git.CheckoutOptions{Ref: "feature"})
		Expect(err).ToNot(HaveOccurred())
		Expect(checkout.Release()).To(Succeed())

		threeDot := git.Range{Base: "main", Head: "feature", ThreeDot: true}
		resolved, err := cache.ResolveRange(ctx, repo, threeDot)
		Expect(err).ToNot(HaveOccurred())
		Expect(resolved).To(Equal(git.ResolvedRange{Base: fixture.Main, Head: fixture.Feature, BaseTip: fixture.Main, MergeBase: fixture.Main, Ahead: 1}))

		hotfix := fixture.commitOn(fixtureCommit{Branch: "main", Path: "hotfix.txt", Content: "fix\n", Message: "hotfix"})
		resolved, err = cache.ResolveRange(ctx, repo, threeDot)
		Expect(err).ToNot(HaveOccurred())
		Expect(resolved).To(Equal(git.ResolvedRange{Base: fixture.Main, Head: fixture.Feature, BaseTip: hotfix, MergeBase: fixture.Main, Ahead: 1, Behind: 1}))

		resolved, err = cache.ResolveRange(ctx, repo, git.Range{Base: "main", Head: "feature"})
		Expect(err).ToNot(HaveOccurred())
		Expect(resolved).To(Equal(git.ResolvedRange{Base: hotfix, Head: fixture.Feature, BaseTip: hotfix, MergeBase: fixture.Main, Ahead: 1, Behind: 1}))
	})

	It("resolves a pull request's diff from the merge base of its head with its base branch", func(ctx SpecContext) {
		hotfix := fixture.commitOn(fixtureCommit{Branch: "main", Path: "hotfix.txt", Content: "fix\n", Message: "hotfix"})
		diff, err := git.PullRequest{Number: 1, Base: "main", HeadSHA: fixture.Feature}.Range()
		Expect(err).ToNot(HaveOccurred())

		resolved, err := cache.ResolveRange(ctx, repo, diff)
		Expect(err).ToNot(HaveOccurred())
		Expect(resolved).To(Equal(git.ResolvedRange{Base: fixture.Main, Head: fixture.Feature, BaseTip: hotfix, MergeBase: fixture.Main, Ahead: 1, Behind: 1}))
	})

	It("refuses an unknown ref", func(ctx SpecContext) {
		_, err := cache.Log(ctx, repo, git.LogOptions{Base: "main", Head: "missing"})
		Expect(err).To(MatchError(ContainSubstring(`ref "missing" not found`)))
	})
})
