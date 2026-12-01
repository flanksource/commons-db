package git_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"time"

	rpchttp "github.com/flanksource/clicky/rpc/http"
	"github.com/flanksource/commons-db/git"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Cache.Maintain", func() {
	It("rejects a mirror symlink that escapes the cache root before running git", func(ctx SpecContext) {
		cache := &git.Cache{Root: GinkgoT().TempDir()}
		outside := newBareRepo("outside-cache")
		Expect(os.MkdirAll(filepath.Join(cache.Root, "v2", "owner"), 0700)).To(Succeed())
		Expect(os.Symlink(outside.Path, filepath.Join(cache.Root, "v2", "owner", "mirror.git"))).To(Succeed())
		timed, timings := rpchttp.WithTimings(ctx)
		Expect(cache.Maintain(timed, git.MaintainOptions{PinTTL: time.Hour, Owners: []string{"owner"}})).NotTo(Succeed())
		collections, _ := timings.Counter("git_maintenance", "ops")
		Expect(collections).To(BeZero())
	})

	It("expires pins unused for the TTL, collects garbage and re-pins an expired commit on its next read", func(ctx SpecContext) {
		fixture := newBareRepo("maintain")
		cache := &git.Cache{Root: GinkgoT().TempDir()}
		repo := mirroredRepository(fixture)
		_, err := cache.Changes(ctx, git.ChangesOptions{Repository: repo, Base: fixture.First, Head: fixture.Main})
		Expect(err).NotTo(HaveOccurred())
		repository := filepath.Join(cache.Root, "v2", repo.URL.CacheKey())
		stale := time.Now().Add(-2 * time.Hour)
		Expect(os.Chtimes(filepath.Join(repository, "pins", fixture.First), stale, stale)).To(Succeed())
		timed, timings := rpchttp.WithTimings(ctx)
		Expect(cache.Maintain(timed, git.MaintainOptions{PinTTL: time.Hour})).To(Succeed())
		collections, _ := timings.Counter("git_maintenance", "ops")
		Expect(collections).To(Equal(int64(1)))
		pins := gitFixture(filepath.Join(repository, "mirror.git"), "for-each-ref", "--format=%(refname)", "refs/commons-cache/commits/")
		Expect(pins).To(Equal("refs/commons-cache/commits/" + fixture.Main))
		_, err = os.Stat(filepath.Join(repository, "pins", fixture.First))
		Expect(err).To(MatchError(fs.ErrNotExist))
		timed, timings = rpchttp.WithTimings(ctx)
		_, err = cache.Changes(timed, git.ChangesOptions{Repository: repo, Base: fixture.First, Head: fixture.Main, Renames: true})
		Expect(err).NotTo(HaveOccurred())
		repins, _ := timings.Counter("git_update_ref", "ops")
		Expect(repins).To(Equal(int64(1)))
	})

	It("removes the lock files a killed git left in an idle mirror before collecting garbage", func(ctx SpecContext) {
		fixture := newBareRepo("maintain-stale-locks")
		cache := &git.Cache{Root: GinkgoT().TempDir()}
		repo := mirroredRepository(fixture)
		_, err := cache.Changes(ctx, git.ChangesOptions{Repository: repo, Base: fixture.First, Head: fixture.Main})
		Expect(err).NotTo(HaveOccurred())
		mirror := filepath.Join(cache.Root, "v2", repo.URL.CacheKey(), "mirror.git")
		// A stale packed-refs.lock fails every garbage collection until it is gone.
		stale := []string{filepath.Join(mirror, "packed-refs.lock"), filepath.Join(mirror, "refs", "heads", "held.lock")}
		for _, lock := range stale {
			Expect(os.WriteFile(lock, nil, 0o644)).To(Succeed())
		}

		Expect(cache.Maintain(ctx, git.MaintainOptions{PinTTL: time.Hour})).To(Succeed())
		for _, lock := range stale {
			Expect(lock).NotTo(BeAnExistingFile())
		}
	})

	It("leaves the lock files of a mirror while one of its worktrees is leased", func(ctx SpecContext) {
		fixture := newBareRepo("maintain-leased-locks")
		cache := &git.Cache{Root: GinkgoT().TempDir()}
		repo := mirroredRepository(fixture)
		worktree, err := cache.Checkout(ctx, repo, git.CheckoutOptions{Ref: "main"})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(worktree.Release)
		// A worktree's commit writes its refs in the mirror holding only its lease, so a lock
		// found then may be that commit's.
		held := filepath.Join(cache.Root, "v2", repo.URL.CacheKey(), "mirror.git", "refs", "heads", "held.lock")
		Expect(os.WriteFile(held, nil, 0o644)).To(Succeed())

		Expect(cache.Maintain(ctx, git.MaintainOptions{PinTTL: time.Hour})).To(Succeed())
		Expect(held).To(BeAnExistingFile())
	})

	It("rejects a non-positive pin TTL", func(ctx SpecContext) {
		cache := &git.Cache{Root: GinkgoT().TempDir()}
		Expect(cache.Maintain(ctx, git.MaintainOptions{})).To(MatchError(ContainSubstring("pin TTL")))
	})

	It("opens a local tree without copying the repository's refs", func(ctx SpecContext) {
		fixture := newBareRepo("scratch-refs")
		for _, branch := range []string{"one", "two", "three"} {
			gitFixture(fixture.Path, "branch", branch, fixture.First)
		}
		cache := &git.Cache{Root: GinkgoT().TempDir()}
		timed, timings := rpchttp.WithTimings(ctx)
		tree, err := cache.OpenTree(timed, git.TreeOptions{Directory: fixture.Path, Revision: "feature"})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(tree.Close()).To(Succeed()) })
		Expect(tree.Info().SHA).To(Equal(fixture.Feature))
		body, err := fs.ReadFile(tree, "feature.txt")
		Expect(err).NotTo(HaveOccurred())
		Expect(string(body)).To(Equal("feature\n"))
		listed, _ := timings.Counter("git_for_each_ref", "ops")
		Expect(listed).To(BeZero())
	})
})
