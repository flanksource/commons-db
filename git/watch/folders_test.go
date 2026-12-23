package watch

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Folders", func() {
	It("reports each observed movement of a folder while the old stream is retained", func() {
		parent := GinkgoT().TempDir()
		folders := &Folders{}
		for _, name := range []string{"first", "second"} {
			path := filepath.Join(parent, name)
			Expect(os.Mkdir(path, 0o755)).To(Succeed())
			info, err := os.Stat(path)
			Expect(err).NotTo(HaveOccurred())
			folders.watched = append(folders.watched, Folder{Path: path, Resolved: path, Info: info})
		}
		first, second := folders.watched[0].Resolved, folders.watched[1].Resolved
		firstMoved := Event{Path: first, RootChanged: true}
		secondMoved := Event{Path: second, RootChanged: true}
		away := filepath.Join(parent, "away")

		Expect(folders.Moved()).To(BeEmpty())
		Expect(os.Rename(first, away)).To(Succeed())
		Expect(folders.Moved()).To(Equal([]Event{firstMoved}))
		Expect(os.Rename(second, filepath.Join(parent, "second-away"))).To(Succeed())
		Expect(folders.Moved()).To(Equal([]Event{secondMoved}))
		Expect(folders.Moved()).To(BeEmpty())

		Expect(os.Rename(away, first)).To(Succeed())
		Expect(folders.Moved()).To(Equal([]Event{firstMoved}))
		Expect(os.Rename(first, away)).To(Succeed())
		Expect(os.Mkdir(first, 0o755)).To(Succeed())
		Expect(folders.Moved()).To(Equal([]Event{firstMoved}))
		Expect(folders.Moved()).To(BeEmpty())
	})

	DescribeTable("reach of a change", func(path string, reach Reach) {
		Expect(ReachOf("/work/tree", path)).To(Equal(reach))
	},
		Entry("in the worktree", "/work/tree/docs/a.md", ReachWorktree),
		Entry("in the worktree under another case", "/work/Tree/docs", ReachWorktree),
		Entry("of a file named like Git's folder", "/work/tree/.gitignore", ReachWorktree),
		Entry("of an object", "/work/tree/.git/objects/ab", ReachNone),
		Entry("of a submodule's refs", "/work/tree/.git/modules/sub", ReachWorktree),
		Entry("of the exclude patterns", "/work/tree/.git/info", ReachRepository),
	)
})

var _ = Describe("Metadata stamps", func() {
	It("detects a nested loose ref replacement with unchanged parent and file timestamps", func() {
		root := GinkgoT().TempDir()
		repository := Repository{Root: root, CommonDir: filepath.Join(root, ".git")}
		const branch = "refs/heads/nested/branch"
		ref := filepath.Join(repository.CommonDir, filepath.FromSlash(branch))
		parent := filepath.Dir(ref)
		replacement := filepath.Join(repository.CommonDir, "ref-replacement")
		at := time.Unix(1200, 0)
		Expect(os.MkdirAll(parent, 0o755)).To(Succeed())
		Expect(os.WriteFile(ref, []byte(strings.Repeat("a", 40)+"\n"), 0o644)).To(Succeed())
		Expect(os.WriteFile(replacement, []byte(strings.Repeat("b", 40)+"\n"), 0o644)).To(Succeed())
		for _, path := range []string{ref, parent, replacement} {
			Expect(os.Chtimes(path, at, at)).To(Succeed())
		}
		before, err := repository.StampMetadata()
		Expect(err).NotTo(HaveOccurred())

		Expect(os.Rename(replacement, ref)).To(Succeed())
		Expect(os.Chtimes(parent, at, at)).To(Succeed())
		after, err := repository.StampMetadata()
		Expect(err).NotTo(HaveOccurred())

		Expect(before.Changed(after)).To(Equal([]string{branch}))
	})

	It("finds the index and exclude file of a linked worktree", func() {
		root := GinkgoT().TempDir()
		worktree, common := filepath.Join(root, "linked"), filepath.Join(root, "main", ".git")
		gitDir := filepath.Join(common, "worktrees", "linked")
		for _, folder := range []string{worktree, gitDir, filepath.Join(common, "info")} {
			Expect(os.MkdirAll(folder, 0o755)).To(Succeed())
		}
		Expect(os.WriteFile(filepath.Join(worktree, ".git"), []byte("gitdir: ../main/.git/worktrees/linked\n"), 0o644)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(gitDir, "commondir"), []byte("../..\n"), 0o644)).To(Succeed())
		Expect(OwnIndex(worktree)).To(Equal(filepath.Join(gitDir, "index")))
		before, err := stampVisibility(worktree)
		Expect(err).NotTo(HaveOccurred())

		exclude := filepath.Join(common, "info", "exclude")
		Expect(os.WriteFile(exclude, []byte("*.log\n"), 0o644)).To(Succeed())

		after, err := stampVisibility(worktree)
		Expect(err).NotTo(HaveOccurred())
		Expect(before.Changed(after)).To(Equal([]string{exclude}))
	})
})
