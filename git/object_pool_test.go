package git_test

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"

	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/commons-db/models"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type unavailableAncestry struct {
	recordingProvider
	calls atomic.Int64
}

func (p *unavailableAncestry) RemoteMergeBase(context.Context, git.RemoteMergeBaseOptions) (string, error) {
	p.calls.Add(1)
	return "", errors.New("provider ancestry API unavailable")
}

func organizationFixtures() (bareRepo, bareRepo, *httpRemote) {
	GinkgoHelper()
	donor := newBareRepo("donor")
	fork := newFork(donor)
	Expect(os.Symlink(fork.Path, filepath.Join(donor.Root, filepath.Base(fork.Path)))).To(Succeed())
	return donor, fork, newHTTPRemote(donor.Root, false)
}

func organizationRepository(remote *httpRemote, fixture bareRepo, owner string) *git.Repository {
	repo := newRepository(remote.URL(fixture), git.Auth{Username: remote.User, Password: remote.Password})
	repo.URL.Provider, repo.URL.Owner = models.ConnectionTypeGithub, owner
	return repo
}

var _ = Describe("scoped object pool", func() {
	It("prefetches an exact pooled SHA when the remote is unavailable", func(ctx SpecContext) {
		donor, fork, remote := organizationFixtures()
		forkTip := fork.commitOn(fixtureCommit{Branch: "main", Path: "fork.txt", Content: "fork\n", Message: "fork"})
		source, target := organizationRepository(remote, donor, "example"), organizationRepository(remote, fork, "example")
		cache := &git.Cache{Root: fixtureTempDir()}
		Expect(cache.Fetch(ctx, source, git.FetchOptions{Refs: []git.Ref{branchRef("main")}})).To(Succeed())
		remote.Server.Close()
		Expect(cache.Fetch(ctx, target, git.FetchOptions{Refs: []git.Ref{shaRef(donor.Main)}})).To(Succeed())
		Expect(cache.Fetch(ctx, target, git.FetchOptions{Refs: []git.Ref{shaRef(forkTip)}})).To(MatchError(ContainSubstring(forkTip)))
	})

	DescribeTable("does not receive a repository's pooled history again after it merges a sibling", func(ctx SpecContext, fetch func(context.Context, *git.Cache, *git.Repository, string) error) {
		donor, fork, remote := organizationFixtures()
		GinkgoT().Setenv("GIT_COMMITTER_DATE", "2040-01-01T00:00:00Z")
		history := make([]byte, 1<<20)
		_, err := rand.Read(history)
		Expect(err).NotTo(HaveOccurred())
		fork.commitOn(fixtureCommit{Branch: "main", Path: "history.bin", Content: string(history), Message: "fork history"})
		// More newer sibling commits than git offers in its first round of haves.
		GinkgoT().Setenv("GIT_COMMITTER_DATE", "2040-01-02T00:00:00Z")
		gitFixture(donor.work(), "checkout", "-q", "main")
		for range 40 {
			gitFixture(donor.work(), "commit", "-q", "--allow-empty", "-m", "sibling")
		}
		donor.commitOn(fixtureCommit{Branch: "main", Path: "sibling.txt", Content: "sibling\n", Message: "sibling tip"})

		source, target := organizationRepository(remote, donor, "example"), organizationRepository(remote, fork, "example")
		cache := &git.Cache{Root: fixtureTempDir()}
		for _, repo := range []*git.Repository{target, source} {
			Expect(cache.Fetch(ctx, repo, git.FetchOptions{Refs: []git.Ref{branchRef("main")}})).To(Succeed())
		}
		pooled := remote.PackBytes()
		Expect(pooled).To(BeNumerically(">", len(history)))

		GinkgoT().Setenv("GIT_COMMITTER_DATE", "2040-01-03T00:00:00Z")
		gitFixture(fork.work(), "fetch", "-q", donor.Path, "main:sibling")
		merge := fork.mergeInto("main", "sibling")
		Expect(fetch(ctx, cache, target, merge)).To(Succeed())
		Expect(remote.PackBytes() - pooled).To(BeNumerically("<", len(history)/10))
	},
		Entry("read by commit, into the pool", func(ctx context.Context, cache *git.Cache, repo *git.Repository, sha string) error {
			_, err := cache.Files(ctx, repo, sha)
			return err
		}),
		Entry("fetched by branch, into the mirror", func(ctx context.Context, cache *git.Cache, repo *git.Repository, _ string) error {
			return cache.Fetch(ctx, repo, git.FetchOptions{Refs: []git.Ref{branchRef("main")}})
		}),
	)

	It("uses a sibling's prefetched commit without contacting the requested remote", func(ctx SpecContext) {
		donor, fork, remote := organizationFixtures()
		source := organizationRepository(remote, donor, "Example")
		target := organizationRepository(remote, fork, "example")
		target.Auth = git.Auth{}
		target.Provider = &unavailableAncestry{}
		cache := &git.Cache{Root: fixtureTempDir()}
		Expect(cache.Fetch(ctx, source, git.FetchOptions{Refs: []git.Ref{branchRef("main")}})).To(Succeed())
		remote.Server.Close()
		worktree, err := (&git.Cache{Root: cache.Root}).Checkout(ctx, target, git.CheckoutOptions{Ref: donor.Main, Ephemeral: true})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() {
			if worktree != nil {
				Expect(worktree.Release()).To(Succeed())
			}
		})
		common := gitFixture(worktree.Dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
		Expect(filepath.Base(filepath.Dir(common))).To(Equal(target.URL.CacheKey()))
		Expect(filepath.Join(common, "objects", "info", "alternates")).To(BeAnExistingFile())
		clone := filepath.Join(fixtureTempDir(), "clone")
		_, err = git.Clone(ctx, target, git.CloneOptions{Cache: cache, Dir: clone, Ref: donor.Main})
		Expect(err).NotTo(HaveOccurred())
		Expect(worktree.Release()).To(Succeed())
		worktree = nil
		Expect(os.RemoveAll(cache.Root)).To(Succeed())
		gitFixture(clone, "fsck", "--full")
	})
})
