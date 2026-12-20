package git_test

import (
	"os"
	"path/filepath"

	"github.com/flanksource/commons-db/git"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Cached branch resolution", func() {
	It("skips a remote with no cached mirror", func(ctx SpecContext) {
		repo := newRepository("https://example.invalid/acme/rules.git", git.Auth{})
		cache := &git.Cache{Root: GinkgoT().TempDir()}
		_, err := cache.ResolveCachedBranch(ctx, git.CachedBranchOptions{Repository: repo, Branch: "main"})
		Expect(err).To(MatchError(git.ErrRevisionNotFound))
	})
	It("resolves an existing local branch at its immutable commit", func(ctx SpecContext) {
		fixture := newBareRepo("rules")
		repo := newRepository(fixture.FileURL(), git.Auth{})
		cache := &git.Cache{Root: GinkgoT().TempDir()}
		resolved, err := cache.ResolveCachedBranch(ctx, git.CachedBranchOptions{Repository: repo, Branch: "refs/heads/main"})
		Expect(err).NotTo(HaveOccurred())
		Expect(resolved).To(Equal(git.LocalRevision{Root: fixture.Path, Bare: true, Commit: fixture.Main}))
	})
	It("pins a cached remote branch without contacting the remote", func(ctx SpecContext) {
		fixture := newBareRepo("rules")
		repo := newRepository("https://example.invalid/acme/rules.git", git.Auth{})
		cache := &git.Cache{Root: fixtureTempDir()}
		key := repo.URL.CacheKey()
		directory := filepath.Join(cache.Root, "v2", key)
		mirror := filepath.Join(directory, "mirror.git")
		Expect(os.MkdirAll(directory, 0o755)).To(Succeed())
		gitFixture(directory, "clone", "--bare", fixture.Path, mirror)
		gitFixture(mirror, "update-ref", "refs/commons-cache/repos/"+key+"/heads/main", fixture.First)

		resolved, err := cache.ResolveCachedBranch(ctx, git.CachedBranchOptions{Repository: repo, Branch: "main"})
		Expect(err).NotTo(HaveOccurred())
		Expect(resolved.Commit).To(Equal(fixture.First))
		Expect(filepath.Join(directory, "pins", fixture.First)).To(BeAnExistingFile())
	})
})
