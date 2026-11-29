package git_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"

	"github.com/flanksource/commons-db/git"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Local history reads", func() {
	It("lists HEAD's newest commits nearest first, with their parents and subjects", func(ctx SpecContext) {
		fixture := newBareRepo("local-log")
		commits, err := git.LocalLog(ctx, git.LocalLogOptions{Directory: fixture.work(), Limit: 2})
		Expect(err).NotTo(HaveOccurred())
		Expect(commits).To(HaveLen(2))
		Expect([][]string{{commits[0].SHA, commits[0].Subject}, commits[0].Parents, {commits[1].SHA, commits[1].Subject}, commits[1].Parents}).To(Equal([][]string{
			{fixture.Feature, "feature"}, {fixture.Main}, {fixture.Main, "second"}, {fixture.First},
		}))
	})

	It("reads a commit's parents, and none for a root commit", func(ctx SpecContext) {
		fixture := newBareRepo("local-parents")
		parents, err := git.LocalParents(ctx, git.LocalRevisionOptions{Directory: fixture.work(), Revision: fixture.Feature})
		Expect(err).NotTo(HaveOccurred())
		root, err := git.LocalParents(ctx, git.LocalRevisionOptions{Directory: fixture.work(), Revision: fixture.First})
		Expect(err).NotTo(HaveOccurred())
		Expect([][]string{parents, root}).To(Equal([][]string{{fixture.Main}, {}}))
	})

	It("lists local and remote-tracking branches, without a remote's symbolic HEAD", func(ctx SpecContext) {
		fixture := newBareRepo("local-branches")
		gitFixture(fixture.work(), "remote", "add", "origin", fixture.FileURL())
		gitFixture(fixture.work(), "fetch", "-q", "origin")
		gitFixture(fixture.work(), "remote", "set-head", "origin", "main")
		branches, err := git.LocalBranches(ctx, fixture.work())
		Expect(err).NotTo(HaveOccurred())
		names := map[string]string{}
		for _, branch := range branches {
			names[branch.Name] = branch.SHA
		}
		Expect(names).To(Equal(map[string]string{"feature": fixture.Feature, "main": fixture.Main, "origin/feature": fixture.Feature, "origin/main": fixture.Main}))
	})

	DescribeTable("expands a revision spec into the commits it includes and excludes",
		func(ctx SpecContext, spec func(bareRepo) string, expected func(bareRepo) git.LocalRevisionSet) {
			fixture := newBareRepo("local-expand")
			set, err := git.ExpandLocalRevisions(ctx, git.LocalRevisionOptions{Directory: fixture.work(), Revision: spec(fixture)})
			Expect(err).NotTo(HaveOccurred())
			Expect(set).To(Equal(expected(fixture)))
		},
		Entry("one revision", func(bareRepo) string { return "feature" },
			func(f bareRepo) git.LocalRevisionSet { return git.LocalRevisionSet{Include: []string{f.Feature}} }),
		Entry("a range", func(bareRepo) string { return "main..feature" },
			func(f bareRepo) git.LocalRevisionSet {
				return git.LocalRevisionSet{Include: []string{f.Feature}, Exclude: []string{f.Main}}
			}),
	)

	It("writes the full-index patch between two commits", func(ctx SpecContext) {
		fixture := newBareRepo("local-patch")
		patch, err := git.LocalPatch(ctx, git.LocalPatchOptions{Directory: fixture.work(), From: fixture.Main, To: fixture.Feature})
		Expect(err).NotTo(HaveOccurred())
		blob := gitFixture(fixture.work(), "rev-parse", fixture.Feature+":feature.txt")
		Expect(string(patch)).To(And(ContainSubstring("+++ b/feature.txt"), ContainSubstring("index "+"0000000000000000000000000000000000000000.."+blob)))
	})

	It("writes the patch from a commit to the worktree, with untracked files as new only when asked, leaving the index alone", func(ctx SpecContext) {
		fixture := newBareRepo("local-patch-worktree")
		writeFixtureFile(fixture.work(), "README.md", "edited\n")
		writeFixtureFile(fixture.work(), "new.txt", "new\n")
		index, err := os.ReadFile(filepath.Join(fixture.work(), ".git", "index"))
		Expect(err).NotTo(HaveOccurred())
		tracked, err := git.LocalPatch(ctx, git.LocalPatchOptions{Directory: fixture.work(), From: fixture.Feature})
		Expect(err).NotTo(HaveOccurred())
		untracked, err := git.LocalPatch(ctx, git.LocalPatchOptions{Directory: fixture.work(), From: fixture.Feature, Untracked: true})
		Expect(err).NotTo(HaveOccurred())
		Expect([]bool{bytes.Contains(tracked, []byte("+edited")), bytes.Contains(tracked, []byte("+++ b/new.txt")), bytes.Contains(untracked, []byte("+++ b/new.txt"))}).
			To(Equal([]bool{true, false, true}))
		Expect(os.ReadFile(filepath.Join(fixture.work(), ".git", "index"))).To(Equal(index))
	})

	It("reads a file at a commit as a checkout writes it, with its attributes applied", func(ctx SpecContext) {
		fixture := newBareRepo("local-checkout-file")
		writeFixtureFile(fixture.work(), ".gitattributes", "README.md eol=crlf\n")
		content, err := git.ReadLocalCheckoutFile(ctx, git.LocalCheckoutFileOptions{Directory: fixture.work(), Commit: fixture.Main, Path: "README.md"})
		Expect(err).NotTo(HaveOccurred())
		Expect(string(content)).To(Equal("second\r\n"))
	})
})

var _ = Describe("Local remote reads", func() {
	It("fetches a remote's refs into the local repository, and lists the refs a remote advertises", func(ctx SpecContext) {
		fixture := newBareRepo("local-fetch")
		work := fixtureTempDir()
		gitFixture(work, "init", "-q", "-b", "main")
		_, err := git.ListLocalRemoteRefs(ctx, git.LocalRemoteRefsOptions{Directory: work, Remote: "origin", Patterns: []string{"refs/heads/*"}})
		Expect(errors.Is(err, git.ErrRemoteNotConfigured)).To(BeTrue(), "%v", err)

		gitFixture(work, "remote", "add", "origin", fixture.FileURL())
		refs, err := git.ListLocalRemoteRefs(ctx, git.LocalRemoteRefsOptions{Directory: work, Remote: "origin", Patterns: []string{"refs/heads/*"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(refs).To(ConsistOf(
			git.Ref{Name: "feature", FullName: "refs/heads/feature", SHA: fixture.Feature, Kind: git.RefBranch},
			git.Ref{Name: "main", FullName: "refs/heads/main", SHA: fixture.Main, Kind: git.RefBranch},
		))
		Expect(git.FetchLocal(ctx, git.LocalFetchOptions{Directory: work, Remote: "origin", Refspecs: []string{"refs/heads/feature:refs/probe/feature"}})).To(Succeed())
		Expect(gitFixture(work, "rev-parse", "refs/probe/feature")).To(Equal(fixture.Feature))
	})
})
