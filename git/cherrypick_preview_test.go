package git_test

import (
	"errors"
	"path/filepath"

	"github.com/flanksource/commons-db/git"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Cache.PreviewCherryPick", func() {
	var (
		upstream, fork bareRepo
		cache          *git.Cache
		repo, source   *git.Repository
	)
	BeforeEach(func() {
		upstream = newBareRepo("rules")
		fork = newFork(upstream)
		cache = &git.Cache{Root: GinkgoT().TempDir()}
		repo, source = newRepository(fork.FileURL(), git.Auth{}), newRepository(upstream.FileURL(), git.Auth{})
	})
	mirrorObjects := func() (counts []string) {
		GinkgoHelper()
		for _, r := range []*git.Repository{repo, source} {
			mirror := filepath.Join(cache.Root, "v2", r.URL.CacheKey(), "mirror.git")
			counts = append(counts, gitFixture(mirror, "count-objects", "-v"))
		}
		return counts
	}

	It("tries commits of another repository in order, returning those already on the base", func(ctx SpecContext) {
		first := upstream.commitOn(fixtureCommit{Branch: "main", Path: "rule.xml", Content: "<One/>\n", Message: "one"})
		second := upstream.commitOn(fixtureCommit{Branch: "main", Path: "rule.xml", Content: "<Two/>\n", Message: "two"})
		fork.commitOn(fixtureCommit{Branch: "main", Path: "rule.xml", Content: "<One/>\n", Message: "one, by hand"})

		skipped, err := cache.PreviewCherryPick(ctx, repo, git.CherryPickPreviewOptions{Base: "main", CherryPick: []string{first, second}, Source: source})

		Expect(err).NotTo(HaveOccurred())
		Expect(skipped).To(Equal([]string{first}))
	})

	It("builds each pick on the ones before it, leaving the mirrors' objects alone", func(ctx SpecContext) {
		first := upstream.commitOn(fixtureCommit{Branch: "main", Path: "rule.xml", Content: "<One/>\n", Message: "one"})
		second := upstream.commitOn(fixtureCommit{Branch: "main", Path: "rule.xml", Content: "<Two/>\n", Message: "two"})
		_, err := cache.Log(ctx, repo, git.LogOptions{Base: "main", Head: "main", HeadFrom: source})
		Expect(err).NotTo(HaveOccurred())
		before := mirrorObjects()

		_, err = cache.PreviewCherryPick(ctx, repo, git.CherryPickPreviewOptions{Base: "main", CherryPick: []string{second}, Source: source})
		Expect(err).To(MatchError(ContainSubstring(second)), "the second pick applies without the first")

		skipped, err := cache.PreviewCherryPick(ctx, repo, git.CherryPickPreviewOptions{Base: "main", CherryPick: []string{first, second}, Source: source})
		Expect(err).NotTo(HaveOccurred())
		Expect(skipped).To(BeEmpty())
		Expect(mirrorObjects()).To(Equal(before))
	})

	It("reads a cache whose path contains a colon", func(ctx SpecContext) {
		cache.Root = filepath.Join(GinkgoT().TempDir(), "cache:colon")
		change := upstream.commitOn(fixtureCommit{Branch: "main", Path: "rule.xml", Content: "<One/>\n", Message: "one"})

		skipped, err := cache.PreviewCherryPick(ctx, repo, git.CherryPickPreviewOptions{Base: "main", CherryPick: []string{change}, Source: source})

		Expect(err).NotTo(HaveOccurred())
		Expect(skipped).To(BeEmpty())
	})

	It("names the commit and files that do not apply, leaving the remote and the mirrors' objects alone", func(ctx SpecContext) {
		change := upstream.commitOn(fixtureCommit{Branch: "main", Path: "README.md", Content: "upstream\n", Message: "upstream"})
		local := fork.commitOn(fixtureCommit{Branch: "main", Path: "README.md", Content: "local\n", Message: "local"})
		_, err := cache.Log(ctx, repo, git.LogOptions{Base: "main", Head: "main", HeadFrom: source})
		Expect(err).NotTo(HaveOccurred())
		before := mirrorObjects()

		_, err = cache.PreviewCherryPick(ctx, repo, git.CherryPickPreviewOptions{Base: "main", CherryPick: []string{change}, Source: source})

		conflict, ok := errors.AsType[*git.CherryPickConflictError](err)
		Expect(ok).To(BeTrue(), "%v", err)
		Expect(*conflict).To(Equal(git.CherryPickConflictError{Commit: change, Files: []string{"README.md"}}))
		Expect(gitFixture(fork.Path, "rev-parse", "refs/heads/main")).To(Equal(local))
		Expect(mirrorObjects()).To(Equal(before))
	})

	It("requires full commit SHAs", func(ctx SpecContext) {
		_, err := cache.PreviewCherryPick(ctx, repo, git.CherryPickPreviewOptions{Base: "main", CherryPick: []string{"abc"}})
		Expect(err).To(MatchError(ContainSubstring("full 40-character")))
	})
})
