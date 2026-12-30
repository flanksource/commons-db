package git_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing/fstest"

	"github.com/flanksource/clicky/exec/observe"
	rpchttp "github.com/flanksource/clicky/rpc/http"
	"github.com/flanksource/commons-db/git"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("native Git tree filesystem", func() {
	It("reads selected files without recursively listing unrelated paths", func(ctx SpecContext) {
		fixture := newBareRepo("selected-tree")
		fixture.commitOn(fixtureCommit{Branch: "main", Path: "rules/rule.xml", Content: "<Rule/>", Message: "Add rule"})
		head := fixture.commitOn(fixtureCommit{Branch: "main", Path: "unrelated/deep/file.txt", Content: "Unrelated", Message: "Add unrelated path"})
		cache := &git.Cache{Root: GinkgoT().TempDir()}
		trace := argvRecorder()
		tree, err := cache.OpenTree(ctx, git.TreeOptions{Directory: fixture.Path, Revision: head})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(tree.Close()).To(Succeed()) })
		body, err := fs.ReadFile(tree, "rules/rule.xml")
		Expect(err).NotTo(HaveOccurred())
		Expect(string(body)).To(Equal("<Rule/>"))
		commands, err := os.ReadFile(trace)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(commands)).NotTo(ContainSubstring("ls-tree -r"))
		entries, err := fs.ReadDir(tree, "unrelated")
		Expect(err).NotTo(HaveOccurred())
		Expect(entries).To(HaveLen(1))
		Expect(entries[0].Name()).To(Equal("deep"))
	})

	It("reads every file of one directory through a single listing of that directory", func(ctx SpecContext) {
		fixture := newBareRepo("directory-listing")
		names := []string{"a.xml", "b.xml", "c.xml"}
		for _, name := range names {
			writeFixtureFile(fixture.work(), "rules/"+name, "<"+name+"/>")
		}
		head := fixture.commitOn(fixtureCommit{Branch: "main", Path: "elsewhere/d.xml", Content: "<d/>", Message: "Add rules"})
		cache := &git.Cache{Root: GinkgoT().TempDir()}
		timed, timings := rpchttp.WithTimings(ctx)
		tree, err := cache.OpenTree(timed, git.TreeOptions{Directory: fixture.Path, Revision: head})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(tree.Close()).To(Succeed()) })
		for _, name := range names {
			body, err := fs.ReadFile(tree, "rules/"+name)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(body)).To(Equal("<" + name + "/>"))
		}
		_, err = fs.Stat(tree, "rules/missing.xml")
		Expect(err).To(MatchError(fs.ErrNotExist))
		listings, _ := timings.Counter("git_ls_tree", "ops")
		Expect(listings).To(Equal(int64(1)))
	})

	It("reads files of many directories without listing each directory", func(ctx SpecContext) {
		fixture := newBareRepo("many-directories")
		names := make([]string, 50)
		for i := range names {
			names[i] = fmt.Sprintf("rules/%02d/data.xml", i)
			writeFixtureFile(fixture.work(), names[i], names[i])
		}
		head := fixture.commitOn(fixtureCommit{Branch: "main", Path: "elsewhere/d.xml", Content: "<d/>", Message: "Add rules"})
		cache := &git.Cache{Root: GinkgoT().TempDir()}
		timed, timings := rpchttp.WithTimings(ctx)
		tree, err := cache.OpenTree(timed, git.TreeOptions{Directory: fixture.Path, Revision: head})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(tree.Close()).To(Succeed()) })
		for _, name := range names {
			body, err := fs.ReadFile(tree, name)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(body)).To(Equal(name))
		}
		_, err = fs.Stat(tree, "rules/missing/data.xml")
		Expect(err).To(MatchError(fs.ErrNotExist))
		listings, _ := timings.Counter("git_ls_tree", "ops")
		Expect(listings).To(Equal(int64(9)), "eight directories, then the whole tree once")
	})

	It("keeps gitlink errors local after switching to recursive listings", func(ctx SpecContext) {
		fixture := newBareRepo("gitlink-listing")
		for i := range 12 {
			writeFixtureFile(fixture.work(), fmt.Sprintf("rules/%02d/data.xml", i), "<Rule/>")
		}
		fixture.commitOn(fixtureCommit{Branch: "main", Path: "vendor/file", Content: "local", Message: "Add files"})
		head := fixture.changeOn("main", "Add gitlink", "update-index", "--add", "--cacheinfo", "160000,"+fixture.Main+",vendor/link")
		cache := &git.Cache{Root: GinkgoT().TempDir()}
		timed, timings := rpchttp.WithTimings(ctx)
		tree, err := cache.OpenTree(timed, git.TreeOptions{Directory: fixture.Path, Revision: head})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(tree.Close)
		for i := range 12 {
			body, err := fs.ReadFile(tree, fmt.Sprintf("rules/%02d/data.xml", i))
			Expect(err).NotTo(HaveOccurred())
			Expect(string(body)).To(Equal("<Rule/>"))
		}
		_, err = fs.ReadDir(tree, "vendor")
		Expect(err).To(MatchError(git.ErrUnsupportedSource))
		_, err = fs.ReadFile(tree, "vendor/file")
		Expect(err).To(MatchError(git.ErrUnsupportedSource))
		listings, _ := timings.Counter("git_ls_tree", "ops")
		Expect(listings).To(Equal(int64(9)))
	})

	It("remembers a failed directory listing without exposing partial entries", func(ctx SpecContext) {
		fixture := newBareRepo("partial-listing")
		fixture.commitOn(fixtureCommit{Branch: "main", Path: "mods/a.txt", Content: "local", Message: "Add file"})
		head := fixture.changeOn("main", "Add gitlink", "update-index", "--add", "--cacheinfo", "160000,"+fixture.Main+",mods/z")
		cache := &git.Cache{Root: GinkgoT().TempDir()}
		timed, timings := rpchttp.WithTimings(ctx)
		tree, err := cache.OpenTree(timed, git.TreeOptions{Directory: fixture.Path, Revision: head})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(tree.Close)
		for range 2 {
			_, err = fs.ReadFile(tree, "mods/a.txt")
			Expect(err).To(MatchError(git.ErrUnsupportedSource))
		}
		_, err = fs.ReadDir(tree, "mods")
		Expect(err).To(MatchError(git.ErrUnsupportedSource))
		listings, _ := timings.Counter("git_ls_tree", "ops")
		Expect(listings).To(Equal(int64(1)))
	})

	DescribeTable("reads sibling directories beside a root gitlink", func(ctx SpecContext, openFirst bool) {
		fixture := newBareRepo("root-link")
		writeFixtureFile(fixture.work(), "local.txt", "local")
		fixture.commitOn(fixtureCommit{Branch: "main", Path: "rules/a.xml", Content: "<Rule/>", Message: "Add rules"})
		head := fixture.changeOn("main", "Add gitlink", "update-index", "--add", "--cacheinfo", "160000,"+fixture.Main+",link")
		cache := &git.Cache{Root: GinkgoT().TempDir()}
		tree, err := cache.OpenTree(ctx, git.TreeOptions{Directory: fixture.Path, Revision: head})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(tree.Close)
		if openFirst {
			dir, err := tree.Open("rules")
			Expect(err).NotTo(HaveOccurred())
			Expect(dir.Close()).To(Succeed())
		}
		entries, err := fs.ReadDir(tree, "rules")
		Expect(err).NotTo(HaveOccurred())
		Expect(entries).To(HaveLen(1))
		Expect(entries[0].Name()).To(Equal("a.xml"))
		dir, err := tree.Open("rules")
		Expect(err).NotTo(HaveOccurred())
		Expect(dir.Close()).To(Succeed())
		_, err = fs.ReadDir(tree, ".")
		Expect(err).To(MatchError(git.ErrUnsupportedSource))
		for _, name := range []string{"local.txt", "missing"} {
			_, err = fs.ReadFile(tree, name)
			Expect(err).To(MatchError(git.ErrUnsupportedSource))
		}
	}, Entry("with Open first", true), Entry("with ReadDir first", false))

	It("reports the git commands it runs to an exec observer", func(ctx SpecContext) {
		fixture := newBareRepo("observed-tree")
		head := fixture.commitOn(fixtureCommit{Branch: "main", Path: "rules/rule.xml", Content: "<Rule/>", Message: "Add rule"})
		cache := &git.Cache{Root: GinkgoT().TempDir()}
		tree, err := cache.OpenTree(ctx, git.TreeOptions{Directory: fixture.Path, Revision: head})
		Expect(err).NotTo(HaveOccurred())
		commands := make(chan string, 64)
		release := observe.Exec(func(event observe.Event) { commands <- strings.Join(event.Args, " ") })
		defer release()
		_, err = fs.ReadFile(tree, "rules/rule.xml")
		Expect(errors.Join(err, tree.Close())).To(Succeed())
		release()
		close(commands)
		var ran []string
		for command := range commands {
			ran = append(ran, command)
		}
		Expect(ran).To(ContainElements(ContainSubstring("ls-tree"), ContainSubstring("cat-file")))
	})

	It("exposes object IDs and blob sizes of listed entries", func(ctx SpecContext) {
		fixture := newBareRepo("tree-objects")
		const body = "<Rule/>\n"
		head := fixture.commitOn(fixtureCommit{Branch: "main", Path: "rules/rule.xml", Content: body, Message: "Add rule"})
		cache := &git.Cache{Root: GinkgoT().TempDir()}
		tree, err := cache.OpenTree(ctx, git.TreeOptions{Directory: fixture.Path, Revision: head})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(tree.Close()).To(Succeed()) })
		root, err := fs.ReadDir(tree, ".")
		Expect(err).NotTo(HaveOccurred())
		rules, err := fs.ReadDir(tree, "rules")
		Expect(err).NotTo(HaveOccurred())
		Expect(rules).To(HaveLen(1))
		info, err := rules[0].Info()
		Expect(err).NotTo(HaveOccurred())
		directory, directoryOK := git.ObjectID(root[1])
		file, fileOK := git.ObjectID(rules[0])
		Expect([]any{root[1].Name(), directory, directoryOK, file, fileOK, info.Size()}).To(Equal([]any{
			"rules", gitFixture(fixture.Path, "rev-parse", head+":rules"), true,
			gitFixture(fixture.Path, "rev-parse", head+":rules/rule.xml"), true, int64(len(body))}))
		_, ok := git.ObjectID(fs.FileInfoToDirEntry(info))
		Expect(ok).To(BeFalse())
	})

	It("reports the selected commit without inspecting a checkout or loading its history", func(ctx SpecContext) {
		fixture := newBareRepo("tree-provenance")
		sha := fixture.commitOn(fixtureCommit{Branch: "main", Path: "rule.xml", Content: "<Old/>", Message: "Original rule"})
		fixture.commitOn(fixtureCommit{Branch: "main", Path: "rule.xml", Content: "<New/>", Message: "Later rule"})
		cache := &git.Cache{Root: GinkgoT().TempDir()}
		recorder := argvRecorder()
		tree, err := cache.OpenTree(ctx, git.TreeOptions{Directory: fixture.Path, Revision: sha})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(tree.Close()).To(Succeed()) })
		metadata, err := tree.Metadata(git.InspectOptions{RepositoryHint: fixture.FileURL(), BranchHint: "main"})
		Expect(err).NotTo(HaveOccurred())
		Expect(metadata.SHA).To(Equal(sha))
		Expect(metadata.Branch).To(Equal("main"))
		Expect(metadata.LastCommit.Subject).To(Equal("Original rule"))
		Expect(metadata.Dirty.Clean()).To(BeTrue())
		commands, err := os.ReadFile(recorder)
		Expect(err).NotTo(HaveOccurred())
		for _, command := range []string{"status", "worktree", "--unshallow", "ls-remote"} {
			Expect(string(commands)).NotTo(ContainSubstring(command))
		}
	})

	It("reads a bare commit through one object process without materializing files", func(ctx SpecContext) {
		fixture := newBareRepo("tree")
		const name = "[Plan]\trule\n.xml"
		const body = "<Rule>\x00\xff</Rule>\n"
		fixture.commitOn(fixtureCommit{Branch: "main", Path: "rules/" + name, Content: body, Message: "Add rule"})
		head := fixture.commitOn(fixtureCommit{Branch: "main", Path: "rules/empty.xml", Message: "Add empty rule"})
		cache := &git.Cache{Root: GinkgoT().TempDir()}
		log := argvRecorder()
		tree, err := cache.OpenTree(ctx, git.TreeOptions{Directory: fixture.Path, Revision: head})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(tree.Close()).To(Succeed()) })
		Expect(tree.Info().SHA).To(Equal(head))
		content, err := fs.ReadFile(tree, "rules/"+name)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(content)).To(Equal(body))
		empty, err := fs.ReadFile(tree, "rules/empty.xml")
		Expect(err).NotTo(HaveOccurred())
		Expect(empty).To(BeEmpty())
		_, err = fs.ReadFile(tree, "rules/absent.xml")
		Expect(err).To(MatchError(fs.ErrNotExist))
		entries, err := fs.ReadDir(tree, "rules")
		Expect(err).NotTo(HaveOccurred())
		Expect(entries).To(HaveLen(2))
		Expect(entries[0].Name()).To(Equal(name))
		var paths []string
		Expect(fs.WalkDir(tree, ".", func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			paths = append(paths, path)
			return nil
		})).To(Succeed())
		Expect(paths).To(Equal([]string{".", "README.md", "rules", "rules/" + name, "rules/empty.xml"}))
		Expect(fstest.TestFS(tree, "README.md", "rules/"+name, "rules/empty.xml")).To(Succeed())
		Expect(tree.Close()).To(Succeed())
		commands, err := os.ReadFile(log)
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.Count(string(commands), "cat-file --batch")).To(Equal(1))
		Expect(string(commands)).NotTo(ContainSubstring("worktree"))
		Expect(string(commands)).NotTo(ContainSubstring("archive"))
		allocations, err := os.ReadDir(cache.Root)
		Expect(err).NotTo(HaveOccurred())
		Expect(allocations).To(BeEmpty())
		_, err = fs.ReadFile(tree, "README.md")
		Expect(err).To(MatchError(fs.ErrClosed))
	})

	It("keeps a working repository's selected commit after its branch and files change", func(ctx SpecContext) {
		fixture := newBareRepo("pinned-tree")
		head := fixture.commitOn(fixtureCommit{Branch: "main", Path: "rule.xml", Content: "<Old/>", Message: "Add rule"})
		cache := &git.Cache{Root: GinkgoT().TempDir()}
		tree, err := cache.OpenTree(ctx, git.TreeOptions{Directory: fixture.work(), Revision: "main"})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(tree.Close()).To(Succeed()) })
		fixture.commitOn(fixtureCommit{Branch: "main", Path: "rule.xml", Content: "<New/>", Message: "Replace rule"})
		writeFixtureFile(fixture.work(), "rule.xml", "<Dirty/>")
		body, err := fs.ReadFile(tree, "rule.xml")
		Expect(err).NotTo(HaveOccurred())
		Expect([]string{tree.Info().SHA, string(body)}).To(Equal([]string{head, "<Old/>"}))
		_, err = os.Stat(filepath.Join(fixture.work(), "rule.xml"))
		Expect(err).NotTo(HaveOccurred())
	})

	It("opens a pinned cached repository without rediscovering an unavailable remote", func(ctx SpecContext) {
		fixture := newBareRepo("cached-tree")
		cache := &git.Cache{Root: GinkgoT().TempDir()}
		repo := mirroredRepository(fixture)
		_, err := cache.ReadBlobs(ctx, repo, []git.BlobRequest{{SHA: fixture.Main, Path: "README.md"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Rename(fixture.Path, fixture.Path+"-offline")).To(Succeed())
		tree, err := cache.OpenTree(ctx, git.TreeOptions{Repository: repo, Revision: fixture.Main})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(tree.Close()).To(Succeed()) })
		body, err := fs.ReadFile(tree, "README.md")
		Expect(err).NotTo(HaveOccurred())
		Expect(body).NotTo(BeEmpty())
	})

	It("reports request cancellation while releasing its owned process and metadata", func(ctx SpecContext) {
		fixture := newBareRepo("cancelled-tree")
		cache := &git.Cache{Root: GinkgoT().TempDir()}
		request, cancel := context.WithCancel(ctx)
		defer cancel()
		tree, err := cache.OpenTree(request, git.TreeOptions{Directory: fixture.Path, Revision: fixture.Main})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(tree.Close()).To(Succeed()) })
		_, err = fs.ReadFile(tree, "README.md")
		Expect(err).NotTo(HaveOccurred())
		cancel()
		_, err = fs.ReadFile(tree, "README.md")
		Expect(err).To(MatchError(context.Canceled))
		Expect(tree.Close()).To(Succeed())
		entries, err := os.ReadDir(cache.Root)
		Expect(err).NotTo(HaveOccurred())
		Expect(entries).To(BeEmpty())
	})
})
