package git_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/flanksource/commons-db/git"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("monthly snapshot refs", func() {
	It("uses UTC and leaves the live index, worktree and branch unchanged under concurrent capture", func(ctx SpecContext) {
		donor, _, remote := organizationFixtures()
		repo := newRepository(remote.URL(donor), git.Auth{Username: remote.User, Password: remote.Password})
		cache := &git.Cache{Root: fixtureTempDir()}
		folder := fixtureTempDir()
		gitFixture(folder, "init", "-q")
		write := func(name, contents string) {
			Expect(os.WriteFile(filepath.Join(folder, name), []byte(contents), 0600)).To(Succeed())
		}
		write("rule", "staged")
		gitFixture(folder, "add", "rule")
		write("rule", "unstaged")
		write(".gitignore", "ignored\n")
		write("ignored", "skip")
		write("new", "new")
		status := gitFixture(folder, "status", "--porcelain")
		opts := git.SnapshotOptions{Repository: repo, Base: donor.Main, Folder: folder, Namespace: "oipa", Time: time.Date(2027, 1, 1, 1, 0, 0, 0, time.FixedZone("UTC+2", 7200))}
		type result struct {
			sha string
			err error
		}
		done := make(chan result, 2)
		for range 2 {
			go func() { sha, err := cache.Snapshot(ctx, opts); done <- result{sha, err} }()
		}
		a, b := <-done, <-done
		Expect(a.err).NotTo(HaveOccurred())
		Expect(b.err).NotTo(HaveOccurred())
		Expect(a.sha).To(Equal(b.sha))
		mirror := mirrorOf(cache, repo)
		Expect(gitFixture(mirror, "for-each-ref", "--format=%(refname)", "refs/oipa")).To(Equal("refs/oipa/snapshots/202612/" + a.sha))
		Expect(gitFixture(mirror, "ls-tree", "-r", "--name-only", a.sha)).To(Equal(".gitignore\nnew\nrule"))
		Expect(gitFixture(mirror, "show", a.sha+":rule")).To(Equal("unstaged"))
		Expect(gitFixture(folder, "show", ":rule")).To(Equal("staged"))
		Expect(gitFixture(folder, "status", "--porcelain")).To(Equal(status))
	})
	DescribeTable("preserves executable mode in folder snapshots and file overlays", func(ctx SpecContext, inRepo bool) {
		donor, _, remote := organizationFixtures()
		repo := newRepository(remote.URL(donor), git.Auth{Username: remote.User, Password: remote.Password})
		cache := &git.Cache{Root: fixtureTempDir()}
		folder := fixtureTempDir()
		if inRepo {
			gitFixture(folder, "init", "-q")
		}
		const path = "run.sh"
		Expect(os.WriteFile(filepath.Join(folder, path), []byte("#!/bin/sh\n"), 0o755)).To(Succeed())
		sha, err := cache.Snapshot(ctx, git.SnapshotOptions{
			Repository: repo, Base: donor.Main, Namespace: "oipa", Folder: folder,
		})
		Expect(err).NotTo(HaveOccurred())
		mirror := mirrorOf(cache, repo)
		Expect(gitFixture(mirror, "ls-tree", sha, "--", path)).To(HavePrefix("100755 blob "))

		overlay, err := cache.Snapshot(ctx, git.SnapshotOptions{
			Repository: repo, Base: sha, Namespace: "oipa",
			Files: []git.FileChange{{Path: path, Content: []byte("#!/bin/sh\necho updated\n")}},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(overlay).NotTo(Equal(sha))
		Expect(gitFixture(mirror, "ls-tree", overlay, "--", path)).To(HavePrefix("100755 blob "))
	}, Entry("inside a Git repository", true), Entry("outside a Git repository", false))

	DescribeTable("snapshots a file whose name matches scratch index metadata", func(ctx SpecContext, path string) {
		donor, _, remote := organizationFixtures()
		repo := newRepository(remote.URL(donor), git.Auth{Username: remote.User, Password: remote.Password})
		cache := &git.Cache{Root: fixtureTempDir()}
		content := "snapshot content"
		sha, err := cache.Snapshot(ctx, git.SnapshotOptions{
			Repository: repo, Base: donor.Main, Namespace: "oipa",
			Files: []git.FileChange{{Path: path, Content: []byte(content)}},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(gitFixture(mirrorOf(cache, repo), "show", sha+":"+path)).To(Equal(content))
	}, Entry("index", "index"), Entry("index.lock", "index.lock"))

	It("deletes more files than one command line can name", func(ctx SpecContext) {
		donor, _, remote := organizationFixtures()
		repo := newRepository(remote.URL(donor), git.Auth{Username: remote.User, Password: remote.Password})
		cache := &git.Cache{Root: fixtureTempDir()}
		folder := strings.Repeat("a", 200) + "/" + strings.Repeat("b", 200) + "/" + strings.Repeat("c", 200)
		var added, deleted []git.FileChange
		for i := range 4000 {
			path := fmt.Sprintf("%s/%d", folder, i)
			added = append(added, git.FileChange{Path: path, Content: []byte("rule")})
			deleted = append(deleted, git.FileChange{Path: path, Delete: true})
		}
		base, err := cache.Snapshot(ctx, git.SnapshotOptions{Repository: repo, Base: donor.Main, Namespace: "oipa", Files: added})
		Expect(err).NotTo(HaveOccurred())
		sha, err := cache.Snapshot(ctx, git.SnapshotOptions{Repository: repo, Base: base, Namespace: "oipa", Files: deleted})
		Expect(err).NotTo(HaveOccurred())
		mirror := mirrorOf(cache, repo)
		Expect(gitFixture(mirror, "rev-parse", sha+"^{tree}")).To(Equal(gitFixture(mirror, "rev-parse", donor.Main+"^{tree}")))
	})

	It("renames a file by letter case alone, whichever case the disk and the mirror ignore", func(ctx SpecContext) {
		donor, _, remote := organizationFixtures()
		repo := newRepository(remote.URL(donor), git.Auth{Username: remote.User, Password: remote.Password})
		cache := &git.Cache{Root: fixtureTempDir()}
		base, err := cache.Snapshot(ctx, git.SnapshotOptions{Repository: repo, Base: donor.Main, Namespace: "oipa",
			Files: []git.FileChange{{Path: "rules/tr/Notify/XMLDATA.xml", Content: []byte("before")}}})
		Expect(err).NotTo(HaveOccurred())
		mirror := mirrorOf(cache, repo)
		gitFixture(mirror, "config", "core.ignorecase", "true")

		sha, err := cache.Snapshot(ctx, git.SnapshotOptions{Repository: repo, Base: base, Namespace: "oipa", Files: []git.FileChange{
			{Path: "rules/tr/Notify/XMLData.xml", Content: []byte("after")},
			{Path: "rules/tr/Notify/XMLDATA.xml", Delete: true},
		}})

		Expect(err).NotTo(HaveOccurred())
		Expect(gitFixture(mirror, "ls-tree", "-r", "--name-only", sha, "--", "rules/tr/")).To(Equal("rules/tr/Notify/XMLData.xml"))
		Expect(gitFixture(mirror, "show", sha+":rules/tr/Notify/XMLData.xml")).To(Equal("after"))
	})

	It("snapshots folder and file changes with a relative cache root", func(ctx SpecContext) {
		donor, _, remote := organizationFixtures()
		repo := newRepository(remote.URL(donor), git.Auth{Username: remote.User, Password: remote.Password})
		folder := fixtureTempDir()
		GinkgoT().Chdir(fixtureTempDir())
		cache := &git.Cache{Root: "cache"}
		const path = "rule"
		Expect(os.WriteFile(filepath.Join(folder, path), []byte("folder content"), 0o600)).To(Succeed())
		sha, err := cache.Snapshot(ctx, git.SnapshotOptions{
			Repository: repo, Base: donor.Main, Namespace: "oipa", Folder: folder,
		})
		Expect(err).NotTo(HaveOccurred())
		mirror := mirrorOf(cache, repo)
		Expect(gitFixture(mirror, "show", sha+":"+path)).To(Equal("folder content"))
		overlay, err := cache.Snapshot(ctx, git.SnapshotOptions{
			Repository: repo, Base: sha, Namespace: "oipa",
			Files: []git.FileChange{{Path: path, Content: []byte("overlay content")}},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(gitFixture(mirror, "show", overlay+":"+path)).To(Equal("overlay content"))
	})

	It("snapshots a directory that replaced a tracked file without staging the replacement", func(ctx SpecContext) {
		donor, _, remote := organizationFixtures()
		repo := newRepository(remote.URL(donor), git.Auth{Username: remote.User, Password: remote.Password})
		cache := &git.Cache{Root: fixtureTempDir()}
		folder := fixtureTempDir()
		gitFixture(folder, "init", "-q")
		const path = "rule"
		target := filepath.Join(folder, path)
		Expect(os.WriteFile(target, []byte("staged"), 0o600)).To(Succeed())
		gitFixture(folder, "add", "--", path)
		Expect(os.Remove(target)).To(Succeed())
		Expect(os.Mkdir(target, 0o755)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(target, "child"), []byte("replacement"), 0o600)).To(Succeed())
		status := gitFixture(folder, "status", "--porcelain")

		sha, err := cache.Snapshot(ctx, git.SnapshotOptions{
			Repository: repo, Base: donor.Main, Namespace: "oipa", Folder: folder,
		})
		Expect(err).NotTo(HaveOccurred())
		mirror := mirrorOf(cache, repo)
		Expect(gitFixture(mirror, "show", sha+":"+path+"/child")).To(Equal("replacement"))
		Expect(gitFixture(folder, "show", ":"+path)).To(Equal("staged"))
		Expect(gitFixture(folder, "status", "--porcelain")).To(Equal(status))
	})

	DescribeTable("pins one private ref across months and protects eviction", func(ctx SpecContext, pooled bool) {
		donor, _, remote := organizationFixtures()
		repo := newRepository(remote.URL(donor), git.Auth{Username: remote.User, Password: remote.Password})
		if pooled {
			repo = organizationRepository(remote, donor, "example")
		}
		cache := &git.Cache{Root: fixtureTempDir()}
		opts := git.SnapshotOptions{Repository: repo, Base: donor.Main, Namespace: "oipa", Time: time.Date(2026, 12, 31, 23, 30, 0, 0, time.UTC), Files: []git.FileChange{{Path: "rules/data.xml", Content: []byte("snapshot")}}}
		sha, err := cache.Snapshot(ctx, opts)
		Expect(err).NotTo(HaveOccurred())
		Expect(sha).NotTo(Equal(donor.Main))
		remote.Server.Close()
		opts.Time = opts.Time.Add(time.Hour)
		again, err := cache.Snapshot(ctx, opts)
		Expect(err).NotTo(HaveOccurred())
		Expect(again).To(Equal(sha))
		mirror := mirrorOf(cache, repo)
		Expect(gitFixture(mirror, "for-each-ref", "--format=%(refname)", "refs/oipa")).To(Equal("refs/oipa/snapshots/202612/" + sha))
		Expect(gitFixture(mirror, "show", sha+":rules/data.xml")).To(Equal("snapshot"))
		Expect(gitFixture(mirror, "rev-parse", sha+"^")).To(Equal(donor.Main))
		_, err = cache.Evict(ctx, git.EvictOptions{Owner: repo.URL.CacheKey()})
		Expect(err).To(MatchError(ContainSubstring("snapshot")))
		keep := true
		check := git.SnapshotRetention{Repository: repo, Namespace: "oipa", Time: opts.Time, Unused: func(_ context.Context, id string) (bool, error) {
			Expect(id).To(Equal(sha))
			return !keep, nil
		}}
		Expect(cache.PruneSnapshots(ctx, check)).To(Succeed())
		gitFixture(mirror, "gc", "--prune=now")
		Expect(gitFixture(mirror, "show", sha+":rules/data.xml")).To(Equal("snapshot"))
		keep = false
		Expect(cache.PruneSnapshots(ctx, check)).To(Succeed())
		Expect(gitFixture(mirror, "for-each-ref", "--format=%(refname)", "refs/oipa")).To(BeEmpty())
	}, Entry("private", false), Entry("pooled", true))
})
