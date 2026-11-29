package git_test

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/flanksource/commons-db/git"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Local object reads", func() {
	It("reads blobs by full and abbreviated ID, and reports one the repository lacks as missing", func(ctx SpecContext) {
		fixture := newBareRepo("local-blobs")
		readme := gitFixture(fixture.work(), "rev-parse", "HEAD:README.md")
		feature := gitFixture(fixture.work(), "rev-parse", "HEAD:feature.txt")
		blobs, err := git.ReadLocalBlobs(ctx, git.LocalBlobsOptions{Directory: fixture.work(), IDs: []string{readme, feature[:12], "0123456789abcdef0123456789abcdef01234567"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(blobs).To(Equal([]git.LocalBlob{{Content: []byte("second\n")}, {Content: []byte("feature\n")}, {Missing: true}}))
	})

	It("refuses an object that is not a blob", func(ctx SpecContext) {
		fixture := newBareRepo("local-blobs-tree")
		tree := gitFixture(fixture.work(), "rev-parse", "HEAD^{tree}")
		_, err := git.ReadLocalBlobs(ctx, git.LocalBlobsOptions{Directory: fixture.work(), IDs: []string{tree}})
		Expect(err).To(MatchError(ContainSubstring("tree")))
	})

	It("reads every requested file a commit holds and leaves out the ones it does not", func(ctx SpecContext) {
		fixture := newBareRepo("local-files")
		files, err := git.ReadLocalFiles(ctx, git.LocalFilesOptions{Root: fixture.work(), Commit: fixture.Feature, Files: []string{"README.md", "feature.txt", "absent.txt"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(files).To(Equal(map[string]git.LocalFile{
			"README.md":   {Mode: "100644", Type: "blob", ID: gitFixture(fixture.work(), "rev-parse", fixture.Feature+":README.md"), Content: []byte("second\n")},
			"feature.txt": {Mode: "100644", Type: "blob", ID: gitFixture(fixture.work(), "rev-parse", fixture.Feature+":feature.txt"), Content: []byte("feature\n")},
		}))
	})

	It("reports a commit the repository lacks as missing", func(ctx SpecContext) {
		fixture := newBareRepo("local-files-missing")
		_, err := git.ReadLocalFiles(ctx, git.LocalFilesOptions{Root: fixture.work(), Commit: "0123456789abcdef0123456789abcdef01234567", Files: []string{"README.md"}})
		Expect(errors.Is(err, git.ErrRevisionNotFound)).To(BeTrue(), "%v", err)
		Expect(err).To(MatchError(ContainSubstring("0123456789abcdef0123456789abcdef01234567 is missing from")))
	})

	It("hashes worktree files as git stores them", func(ctx SpecContext) {
		fixture := newBareRepo("local-hash")
		writeFixtureFile(fixture.work(), "new.txt", "new\n")
		hashes, err := git.HashLocalFiles(ctx, git.LocalFilesHashOptions{Directory: fixture.work(), Paths: []string{"README.md", "new.txt"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(hashes).To(Equal([]string{gitFixture(fixture.work(), "rev-parse", "HEAD:README.md"), gitFixture(fixture.work(), "hash-object", "new.txt")}))
	})

	DescribeTable("hashes the working tree as HEAD with every tracked change and unignored untracked file, less the kept paths",
		func(ctx SpecContext, change func(work string), keep []string, sameAsHead bool) {
			fixture := newBareRepo("local-tree")
			writeFixtureFile(fixture.work(), ".gitignore", "scratch/\n")
			gitFixture(fixture.work(), "add", ".gitignore")
			gitFixture(fixture.work(), "commit", "-q", "-m", "ignore scratch")
			change(fixture.work())
			index, err := os.ReadFile(filepath.Join(fixture.work(), ".git", "index"))
			Expect(err).NotTo(HaveOccurred())
			trees, err := git.LocalWorktreeTree(ctx, git.LocalWorktreeTreeOptions{Directory: fixture.work(), Keep: keep})
			Expect(err).NotTo(HaveOccurred())
			Expect(trees.Head).To(Equal(gitFixture(fixture.work(), "rev-parse", "HEAD^{tree}")))
			Expect(trees.Worktree == trees.Head).To(Equal(sameAsHead))
			Expect(os.ReadFile(filepath.Join(fixture.work(), ".git", "index"))).To(Equal(index), "the checkout's own index is untouched")
		},
		Entry("a clean checkout", func(string) {}, nil, true),
		Entry("an ignored file", func(work string) { writeFixtureFile(work, "scratch/out.txt", "ignored\n") }, nil, true),
		Entry("an untracked file", func(work string) { writeFixtureFile(work, "new.txt", "new\n") }, nil, false),
		Entry("an edited tracked file", func(work string) { writeFixtureFile(work, "README.md", "edited\n") }, nil, false),
		Entry("an untracked file it keeps at HEAD", func(work string) { writeFixtureFile(work, "results.json", "{}\n") }, []string{"results.json"}, true),
	)
})

var _ = Describe("Local worktrees", func() {
	It("adds a detached worktree at a commit and removes it, and removing one never added is no error", func(ctx SpecContext) {
		fixture := newBareRepo("local-worktree")
		path := filepath.Join(fixtureTempDir(), "worktree")
		options := git.LocalWorktreeOptions{Repository: fixture.work(), Path: path, Commit: fixture.First}
		Expect(git.AddLocalWorktree(ctx, options)).To(Succeed())
		Expect(os.ReadFile(filepath.Join(path, "README.md"))).To(Equal([]byte("first\n")))
		Expect(gitFixture(path, "rev-parse", "HEAD")).To(Equal(fixture.First))

		Expect(git.RemoveLocalWorktree(ctx, options)).To(Succeed())
		_, err := os.Stat(path)
		Expect(errors.Is(err, os.ErrNotExist)).To(BeTrue())
		Expect(gitFixture(fixture.work(), "worktree", "list", "--porcelain")).NotTo(ContainSubstring(path))
		Expect(git.RemoveLocalWorktree(ctx, options)).To(Succeed())
	})
})
