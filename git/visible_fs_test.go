package git_test

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing/fstest"

	"github.com/flanksource/commons-db/git"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func writeFixtureFiles(root string, names ...string) {
	GinkgoHelper()
	for _, name := range names {
		writeFixtureFile(root, name, name+"\n")
	}
}

// visibleFixture is a checkout with every kind of path that decides visibility:
// ignored folders and files, a tracked file an ignore rule matches, a tracked
// file deleted on disk, a folder holding nothing but ignored files, and
// symlinks, one of which replaced a folder of tracked files.
func visibleFixture() string {
	GinkgoHelper()
	root := fixtureTempDir()
	gitFixture(root, "init", "-q")
	writeFixtureFile(root, ".gitignore", "private/\n*.draft.md\ndist/\n!kept.draft.md\n")
	writeFixtureFiles(root, "guide.md", "docs/a.md", "docs/deep/b.md", "docs/deleted.md", "docs/c.draft.md", "docs/kept.draft.md",
		"dist/tracked.md", "dist/built.md", "linked/tracked.md", "outputs/run.draft.md", "outputs/logs/run.draft.md",
		"private/secret.md", "private/sub/more.md", "private/sub/notes.txt")
	gitFixture(root, "add", "-f", ".gitignore", "guide.md", "docs/a.md", "docs/deleted.md", "dist/tracked.md", "linked/tracked.md")
	gitFixture(root, "commit", "-q", "-m", "fixture")
	Expect(os.Remove(filepath.Join(root, "docs", "deleted.md"))).To(Succeed())
	Expect(os.RemoveAll(filepath.Join(root, "linked"))).To(Succeed())
	outside := fixtureTempDir()
	writeFixtureFiles(outside, "tracked.md")
	Expect(os.Symlink(outside, filepath.Join(root, "linked"))).To(Succeed())
	Expect(os.Symlink("guide.md", filepath.Join(root, "alias.md"))).To(Succeed())
	return root
}

func openVisible(ctx SpecContext, root string, overrides ...string) *git.VisibleFilesystem {
	GinkgoHelper()
	visible, err := git.OpenVisibleFilesystem(ctx, git.VisibleOptions{Directory: root, Overrides: overrides})
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(visible.Close)
	return visible
}

func filesIn(visible fs.FS) []string {
	GinkgoHelper()
	files := []string{}
	Expect(fs.WalkDir(visible, ".", func(name string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			files = append(files, name)
		}
		return err
	})).To(Succeed())
	return files
}

// directoryByDirectory is the listing the filesystem replaces: every folder
// read from disk and its children checked by git, one call per folder.
func directoryByDirectory(ctx SpecContext, root, folder string, overrides []string, overrideDirectory string) []string {
	GinkgoHelper()
	children, err := os.ReadDir(filepath.Join(root, folder))
	Expect(err).NotTo(HaveOccurred())
	var paths []git.VisibilityPath
	for _, child := range children {
		if child.Name() != ".git" && child.Type()&fs.ModeSymlink == 0 {
			paths = append(paths, git.VisibilityPath{Path: path.Join(folder, child.Name()), Directory: child.IsDir()})
		}
	}
	checked, err := git.CheckVisibility(ctx, git.VisibilityOptions{Directory: root, Paths: paths, Overrides: overrides, OverrideDirectory: overrideDirectory})
	Expect(err).NotTo(HaveOccurred())
	files := []string{}
	for index, result := range checked {
		switch {
		case !result.Visible:
		case paths[index].Directory:
			files = append(files, directoryByDirectory(ctx, root, result.Path, overrides, overrideDirectory)...)
		default:
			files = append(files, result.Path)
		}
	}
	return files
}

func lsFilesCalls(log string) int {
	GinkgoHelper()
	content, err := os.ReadFile(log)
	if errors.Is(err, fs.ErrNotExist) {
		return 0
	}
	Expect(err).NotTo(HaveOccurred())
	return strings.Count(string(content), " ls-files ")
}

var _ = Describe("Visible filesystem", func() {
	It("is an fs.FS of the tracked and unignored files on disk, from one listing", func(ctx SpecContext) {
		root := visibleFixture()
		log := argvRecorder()
		visible := openVisible(ctx, root)

		Expect(filesIn(visible)).To(Equal([]string{".gitignore", "dist/tracked.md", "docs/a.md", "docs/deep/b.md", "docs/kept.draft.md", "guide.md"}))
		Expect(fstest.TestFS(visible, "guide.md", "docs/deep/b.md", "dist/tracked.md")).To(Succeed())
		Expect(lsFilesCalls(log)).To(Equal(1))
		for _, hidden := range []string{"private", "private/secret.md", "dist/built.md", "docs/deleted.md", "docs/c.draft.md", "alias.md", "linked", "linked/tracked.md", ".git", ".git/config"} {
			_, err := visible.Stat(hidden)
			Expect(err).To(MatchError(fs.ErrNotExist), hidden)
			_, err = visible.ReadFile(hidden)
			Expect(err).To(MatchError(fs.ErrNotExist), hidden)
		}
		_, err := visible.ReadFile("../outside.md")
		Expect(err).To(MatchError(fs.ErrInvalid))
	})

	It("does not follow a file replaced by a symlink after it was listed", func(ctx SpecContext) {
		root := visibleFixture()
		visible := openVisible(ctx, root)
		Expect(os.Remove(filepath.Join(root, "guide.md"))).To(Succeed())
		Expect(os.Symlink("private/secret.md", filepath.Join(root, "guide.md"))).To(Succeed())

		_, err := visible.ReadFile("guide.md")

		Expect(err).To(MatchError(fs.ErrNotExist))
	})

	It("does not follow a folder replaced by a symlink after it was listed", func(ctx SpecContext) {
		root := visibleFixture()
		visible := openVisible(ctx, root)
		writeFixtureFile(root, "private/a.md", "secret")
		Expect(os.Rename(filepath.Join(root, "docs"), filepath.Join(root, "moved"))).To(Succeed())
		Expect(os.Symlink("private", filepath.Join(root, "docs"))).To(Succeed())

		_, err := visible.ReadFile("docs/a.md")
		Expect(err).To(MatchError(fs.ErrNotExist))
		_, err = visible.Stat("docs/a.md")
		Expect(err).To(MatchError(fs.ErrNotExist))
		_, err = visible.Open("docs/a.md")
		Expect(err).To(MatchError(fs.ErrNotExist))
	})

	It("lists nested repositories under their own rules", func(ctx SpecContext) {
		root := visibleFixture()
		nested := filepath.Join(root, "docs", "nested")
		writeFixtureFile(nested, ".gitignore", "own.md\n")
		writeFixtureFiles(nested, "own.md", "x.draft.md", "deep/y.md")
		gitFixture(nested, "init", "-q")

		files := filesIn(openVisible(ctx, root))

		Expect(files).To(ContainElements("docs/nested/.gitignore", "docs/nested/x.draft.md", "docs/nested/deep/y.md"))
		Expect(files).NotTo(ContainElement("docs/nested/own.md"))
		Expect(filesIn(openVisible(ctx, root, "!own.md"))).To(ContainElement("docs/nested/own.md"))
	})

	It("reveals ignored files with one extra listing", func(ctx SpecContext) {
		root := visibleFixture()
		log := argvRecorder()

		visible := openVisible(ctx, root, "docs/deep", "!private", "private/sub", "!run.draft.md")

		Expect(filesIn(visible)).To(Equal([]string{".gitignore", "dist/tracked.md", "docs/a.md", "docs/kept.draft.md", "guide.md",
			"outputs/logs/run.draft.md", "outputs/run.draft.md", "private/secret.md"}))
		Expect(lsFilesCalls(log)).To(Equal(2))
	})

	It("gives a folder its own overrides over the same listing", func(ctx SpecContext) {
		root := visibleFixture()
		log := argvRecorder()
		visible := openVisible(ctx, root)

		docs, err := visible.Sub(ctx, "docs", []string{"a.md"})
		Expect(err).NotTo(HaveOccurred())
		Expect(filesIn(docs)).To(Equal([]string{"deep/b.md", "kept.draft.md"}))
		Expect(docs.ReadFile("deep/b.md")).To(BeEquivalentTo("docs/deep/b.md\n"))
		_, err = docs.Stat("a.md")
		Expect(err).To(MatchError(fs.ErrNotExist))
		Expect(lsFilesCalls(log)).To(Equal(1))

		private, err := visible.Sub(ctx, "private", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(filesIn(private)).To(BeEmpty())
		private, err = visible.Sub(ctx, "private", []string{"!*.md", "!sub"})
		Expect(err).NotTo(HaveOccurred())
		Expect(filesIn(private)).To(Equal([]string{"secret.md", "sub/more.md", "sub/notes.txt"}))
	})

	DescribeTable("lists what checking directory by directory does", func(ctx SpecContext, folder, overrideDirectory string, overrides []string) {
		root := visibleFixture()
		view, err := openVisible(ctx, root).View(ctx, git.VisibleViewOptions{Directory: folder, Overrides: overrides, OverrideDirectory: overrideDirectory})
		Expect(err).NotTo(HaveOccurred())

		files := filesIn(view)
		for index := range files {
			files[index] = path.Join(folder, files[index])
		}

		expected := directoryByDirectory(ctx, root, folder, overrides, overrideDirectory)
		slices.Sort(expected)
		slices.Sort(files)
		Expect(files).To(Equal(expected))
	},
		Entry("no overrides", ".", "", nil),
		Entry("hidden files and folders", ".", ".", []string{"docs/deep", "guide.md"}),
		Entry("a folder hidden and shown again", ".", ".", []string{"docs", "!docs", "a.md"}),
		Entry("revealed files", ".", ".", []string{"!*.draft.md"}),
		Entry("a revealed folder", ".", ".", []string{"!private", "sub"}),
		Entry("a revealed file in a folder that stays hidden", ".", ".", []string{"!secret.md"}),
		Entry("overrides of one folder seen from the root", ".", "docs", []string{"!*.draft.md", "deep"}),
		Entry("a folder below the overrides' folder", "docs/deep", "docs", []string{"b.md"}),
		Entry("an ignored folder", "private/sub", ".", []string{"!more.md"}),
		Entry("a folder of ignored files", "outputs", "outputs", []string{"!*.md"}),
	)

	It("refuses what is not a checkout root, a folder it can view, or open", func(ctx SpecContext) {
		_, err := git.OpenVisibleFilesystem(ctx, git.VisibleOptions{Directory: fixtureTempDir()})
		Expect(err).To(MatchError(git.ErrNotRepository))
		root := visibleFixture()
		_, err = git.OpenVisibleFilesystem(ctx, git.VisibleOptions{Directory: filepath.Join(root, "docs")})
		Expect(err).To(MatchError(ContainSubstring("is not the root of its checkout")))
		visible := openVisible(ctx, root)
		for _, folder := range []string{"missing", "guide.md", "linked", ".git", "../outside"} {
			_, err = visible.Sub(ctx, folder, nil)
			Expect(err).To(HaveOccurred(), folder)
		}
		_, err = visible.Sub(ctx, "docs", []string{"a\nb"})
		Expect(err).To(HaveOccurred())
		_, err = visible.Subscribe(ctx)
		Expect(err).To(MatchError(git.ErrNotWatched))
		Expect(visible.Close()).To(Succeed())
		_, err = visible.ReadFile("guide.md")
		Expect(err).To(MatchError(fs.ErrClosed))
	})
})
