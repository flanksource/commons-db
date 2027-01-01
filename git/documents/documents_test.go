package documents_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/commons-db/git/documents"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestDocuments(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Git documents")
}

var author = git.Signature{Name: "Ada", Email: "ada@example.org"}

func gitAt(dir string, args ...string) string {
	GinkgoHelper()
	command := exec.Command("git", args...)
	command.Dir = dir
	command.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.org",
		"GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.org")
	output, err := command.CombinedOutput()
	Expect(err).NotTo(HaveOccurred(), string(output))
	return strings.TrimSpace(string(output))
}

var _ = Describe("Branch", func() {
	const original = "one\ntwo\nthree\nfour\nfive\n"
	var (
		remote, mainSHA, created string
		branch                   documents.Branch
	)
	write := func(name, text string) git.FileChange {
		return git.FileChange{Path: name, Content: []byte(text)}
	}
	change := func(expected string, files ...git.FileChange) documents.Change {
		return documents.Change{Expected: expected, Message: "docs: edit", Author: author, Files: files}
	}
	read := func(ctx context.Context, name string) string {
		GinkgoHelper()
		snapshot, err := branch.Open(ctx, "")
		Expect(err).NotTo(HaveOccurred())
		defer func() { Expect(snapshot.Close()).To(Succeed()) }()
		content, err := fs.ReadFile(snapshot.Files, name)
		Expect(err).NotTo(HaveOccurred())
		return string(content)
	}
	conflicts := func(err error) []string {
		GinkgoHelper()
		var conflict *documents.ConflictError
		Expect(errors.As(err, &conflict)).To(BeTrue(), "%v", err)
		return conflict.Paths
	}
	head := func() string { return gitAt(remote, "rev-parse", "refs/heads/"+branch.Name) }

	BeforeEach(func(ctx SpecContext) {
		root := GinkgoT().TempDir()
		work := filepath.Join(root, "work")
		Expect(os.Mkdir(work, 0o755)).To(Succeed())
		gitAt(work, "init", "-q", "-b", "main")
		Expect(os.WriteFile(filepath.Join(work, "code.go"), []byte("package code\n"), 0o644)).To(Succeed())
		gitAt(work, "add", "code.go")
		gitAt(work, "commit", "-q", "-m", "first")
		mainSHA = gitAt(work, "rev-parse", "HEAD")
		remote = filepath.Join(root, "remote.git")
		gitAt(root, "clone", "-q", "--bare", work, remote)
		repository, err := git.NewRepository(git.RepositoryOptions{URL: "file://" + remote})
		Expect(err).NotTo(HaveOccurred())
		branch = documents.Branch{Cache: &git.Cache{Root: GinkgoT().TempDir()}, Repository: repository, Name: "rfc/queue", Folder: "rfcs/queue"}
		created, err = branch.Create(ctx, "main", change(mainSHA, write("README.md", original)))
		Expect(err).NotTo(HaveOccurred())
	})

	It("creates the branch with one commit holding only the folder's files", func(ctx SpecContext) {
		Expect(head()).To(Equal(created))
		Expect(gitAt(remote, "rev-parse", created+"^")).To(Equal(mainSHA))
		Expect(gitAt(remote, "diff", "--name-only", mainSHA, created)).To(Equal("rfcs/queue/README.md"))
		Expect(gitAt(remote, "log", "-1", "--format=%an <%ae>", created)).To(Equal("Ada <ada@example.org>"))
		Expect(read(ctx, "README.md")).To(Equal(original))
	})

	It("refuses to create a branch that exists", func(ctx SpecContext) {
		_, err := branch.Create(ctx, "main", change(mainSHA, write("README.md", "other\n")))
		Expect(err).To(MatchError(git.ErrBranchExists))
	})

	It("saves on the expected commit and refuses a stale one", func(ctx SpecContext) {
		saved, err := branch.Save(ctx, change(created, write("README.md", "new\n")))
		Expect(err).NotTo(HaveOccurred())
		Expect(head()).To(Equal(saved))
		_, err = branch.Save(ctx, change(created, write("README.md", "stale\n")))
		Expect(err).To(MatchError(git.ErrBaseMoved))
		Expect(read(ctx, "README.md")).To(Equal("new\n"))
	})

	It("opens an earlier commit", func(ctx SpecContext) {
		_, err := branch.Save(ctx, change(created, write("README.md", "new\n")))
		Expect(err).NotTo(HaveOccurred())
		snapshot, err := branch.Open(ctx, created)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(snapshot.Close)
		Expect(snapshot.SHA).To(Equal(created))
		Expect(fs.ReadFile(snapshot.Files, "README.md")).To(BeEquivalentTo(original))
		_, err = fs.ReadFile(snapshot.Files, "../../code.go")
		Expect(err).To(HaveOccurred())
	})

	DescribeTable("refuses paths outside the folder", func(ctx SpecContext, name string) {
		_, err := branch.Save(ctx, change(created, write(name, "x")))
		Expect(err).To(MatchError(documents.ErrOutsideFolder))
		_, err = branch.Merge(ctx, change(created, write(name, "x")))
		Expect(err).To(MatchError(documents.ErrOutsideFolder))
		Expect(head()).To(Equal(created))
	},
		Entry("parent", "../other/README.md"), Entry("absolute", "/code.go"), Entry("inner parent", "a/../../x"),
		Entry("backslash", `..\code.go`), Entry("the folder", "."), Entry("empty", ""))

	It("requires a folder", func(ctx SpecContext) {
		branch.Folder = ""
		_, err := branch.Open(ctx, "")
		Expect(err).To(MatchError(ContainSubstring("folder")))
	})

	Describe("Merge", func() {
		It("commits directly when the branch has not moved", func(ctx SpecContext) {
			merged, err := branch.Merge(ctx, change(created, write("README.md", "new\n")))
			Expect(err).NotTo(HaveOccurred())
			Expect(gitAt(remote, "rev-parse", merged+"^")).To(Equal(created))
		})

		It("combines edits to different lines", func(ctx SpecContext) {
			saved, err := branch.Save(ctx, change(created, write("README.md", "ONE\ntwo\nthree\nfour\nfive\n")))
			Expect(err).NotTo(HaveOccurred())
			merged, err := branch.Merge(ctx, change(created, write("README.md", "one\ntwo\nthree\nfour\nFIVE\n")))
			Expect(err).NotTo(HaveOccurred())
			Expect(gitAt(remote, "rev-parse", merged+"^")).To(Equal(saved))
			Expect(read(ctx, "README.md")).To(Equal("ONE\ntwo\nthree\nfour\nFIVE\n"))
		})

		It("names every conflicting file and pushes nothing", func(ctx SpecContext) {
			saved, err := branch.Save(ctx, change(created, write("README.md", "ours\n"), write("added.md", "ours\n")))
			Expect(err).NotTo(HaveOccurred())
			_, err = branch.Merge(ctx, change(created, write("README.md", "theirs\n"), write("added.md", "theirs\n"), write("clean.md", "x\n")))
			Expect(conflicts(err)).To(Equal([]string{"README.md", "added.md"}))
			Expect(head()).To(Equal(saved))
		})

		It("reports a deletion of a file changed since as a conflict", func(ctx SpecContext) {
			_, err := branch.Save(ctx, change(created, write("README.md", "ours\n")))
			Expect(err).NotTo(HaveOccurred())
			_, err = branch.Merge(ctx, change(created, git.FileChange{Path: "README.md", Delete: true}))
			Expect(conflicts(err)).To(Equal([]string{"README.md"}))
			Expect(read(ctx, "README.md")).To(Equal("ours\n"))
		})

		It("returns the commit that applied a change when it is repeated after later edits", func(ctx SpecContext) {
			_, err := branch.Save(ctx, change(created, write("README.md", "ONE\ntwo\nthree\nfour\nfive\n")))
			Expect(err).NotTo(HaveOccurred())
			edit := change(created, write("README.md", "one\ntwo\nthree\nfour\nFIVE\n"))
			edit.Message = "docs: edit\n\nReviewed-by: Bea"
			merged, err := branch.Merge(ctx, edit)
			Expect(err).NotTo(HaveOccurred())
			Expect(gitAt(remote, "log", "-1", "--format=%(trailers:key=Reviewed-by,valueonly)%(trailers:key=Document-Change,valueonly)", merged)).
				To(MatchRegexp(`^Bea\s+[0-9a-f]{64}$`))
			later, err := branch.Save(ctx, change(merged, write("README.md", "ONE\ntwo\nthree\nfour\nlater\n")))
			Expect(err).NotTo(HaveOccurred())
			Expect(branch.Merge(ctx, edit)).To(Equal(merged))
			Expect(head()).To(Equal(later))
			edit.Message = "docs: another edit"
			_, err = branch.Merge(ctx, edit)
			Expect(conflicts(err)).To(Equal([]string{"README.md"}))
		})

		It("repeats a deletion that carries the old content", func(ctx SpecContext) {
			remove := change(created, git.FileChange{Path: "README.md", Delete: true, Content: []byte(original)}, write("kept.md", "x"))
			merged, err := branch.Merge(ctx, remove)
			Expect(err).NotTo(HaveOccurred())
			remove.Message = "docs: remove again"
			Expect(branch.Merge(ctx, remove)).To(Equal(merged))
		})

		DescribeTable("requires the full commit the edit was made on", func(ctx SpecContext, expected string) {
			_, err := branch.Merge(ctx, change(expected, write("README.md", "stale\n")))
			Expect(err).To(MatchError(ContainSubstring("full commit")))
			Expect(head()).To(Equal(created))
		}, Entry("none", ""), Entry("a branch", "rfc/queue"))

		It("refuses two edits of one file", func(ctx SpecContext) {
			twice := change(created, write("README.md", "other\n"), write("README.md", original))
			_, err := branch.Merge(ctx, twice)
			Expect(err).To(MatchError(ContainSubstring("more than once")))
			_, err = branch.Save(ctx, twice)
			Expect(err).To(MatchError(ContainSubstring("more than once")))
			Expect(head()).To(Equal(created))
		})

		It("is a no-op when the branch already holds the change", func(ctx SpecContext) {
			edit := change(created, write("README.md", "new\n"))
			first, err := branch.Merge(ctx, edit)
			Expect(err).NotTo(HaveOccurred())
			Expect(branch.Merge(ctx, edit)).To(Equal(first))
			Expect(head()).To(Equal(first))
		})
	})
})
