package git_test

import (
	"os"
	"path/filepath"
	"time"

	"github.com/flanksource/commons-db/git"
	"github.com/gofrs/flock"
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

	Describe("branches at one commit", func() {
		var (
			repo    *git.Repository
			cache   *git.Cache
			fixture bareRepo
		)
		BeforeEach(func() {
			fixture = newBareRepo("rules")
			gitFixture(fixture.Path, "branch", "twin", "main")
			repo = mirroredRepository(fixture)
			cache = &git.Cache{Root: fixtureTempDir()}
		})
		read := func(ctx SpecContext, branch string) error {
			_, err := cache.History(ctx, repo, branch, git.HistoryOptions{})
			return err
		}
		expectRecorded := func(ctx SpecContext) {
			GinkgoHelper()
			for _, branch := range []string{"main", "twin"} {
				resolved, err := cache.ResolveCachedBranch(ctx, git.CachedBranchOptions{Repository: repo, Branch: branch})
				Expect(err).NotTo(HaveOccurred(), branch)
				Expect(resolved.Commit).To(Equal(fixture.Main), branch)
			}
		}

		It("records a branch read after its commit was pinned through another", func(ctx SpecContext) {
			Expect(read(ctx, "main")).To(Succeed())
			Expect(read(ctx, "twin")).To(Succeed())
			expectRecorded(ctx)
		})

		It("records every branch of concurrent reads", func(ctx SpecContext) {
			directory := filepath.Join(cache.Root, "v2", repo.URL.CacheKey())
			Expect(os.MkdirAll(directory, 0o755)).To(Succeed())
			// A reader's lock holds both reads back between finding the commit
			// unpinned and pinning it.
			reader := flock.New(filepath.Join(directory, "mirror.lock"))
			Expect(reader.RLock()).To(Succeed())
			DeferCleanup(reader.Unlock)
			done := make(chan error, 2)
			for _, branch := range []string{"main", "twin"} {
				go func() { done <- read(ctx, branch) }()
			}
			Consistently(done, time.Second).ShouldNot(Receive())
			Expect(reader.Unlock()).To(Succeed())
			for range 2 {
				Eventually(done).WithContext(ctx).Should(Receive(BeNil()))
			}
			expectRecorded(ctx)
		}, SpecTimeout(30*time.Second))
	})
})
