package git_test

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/flanksource/commons-db/git"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Draft", func() {
	const branch = "drafts/ada/specs"
	var fixture bareRepo
	BeforeEach(func() { fixture = newBareRepo("rules") })

	edit := func(expected, text string) git.DraftCommit {
		return git.DraftCommit{Expected: expected, Message: "docs: edit", Author: fixtureSignature,
			Files: []git.FileChange{{Path: "products/life.yaml", Content: []byte(text)}}}
	}
	// checkout clones the fixture and dirties its work tree and index.
	checkout := func() string {
		dir := filepath.Join(fixture.Root, "checkout")
		gitFixture(fixture.Root, "clone", "-q", fixture.Path, dir)
		writeFixtureFile(dir, "README.md", "dirty\n")
		writeFixtureFile(dir, "staged.txt", "staged\n")
		gitFixture(dir, "add", "staged.txt")
		return dir
	}
	local := func(dir string) git.Draft {
		return git.Draft{Directory: dir, Repository: newRepository(fixture.FileURL(), git.Auth{}), Branch: branch}
	}
	mirrored := func() git.Draft {
		return git.Draft{Cache: &git.Cache{Root: fixtureTempDir()}, Repository: mirroredRepository(fixture), Branch: branch}
	}
	base := func() git.Ref { return git.Ref{Name: "main", SHA: fixture.Main, Kind: git.RefBranch} }
	start := func(ctx context.Context, draft git.Draft) string {
		GinkgoHelper()
		Expect(draft.Create(ctx, base())).To(Succeed())
		sha, err := draft.Commit(ctx, edit(fixture.Main, "one\n"))
		Expect(err).NotTo(HaveOccurred())
		return sha
	}
	// pushTheirs pushes a commit on top of the pushed draft from another checkout.
	pushTheirs := func(from string) string {
		GinkgoHelper()
		gitFixture(fixture.work(), "fetch", "-q", fixture.Path, branch)
		return fixture.commitOn(fixtureCommit{Branch: branch, From: from, Path: "theirs.txt", Content: "x\n", Message: "theirs"})
	}
	remoteBranch := func() string {
		return gitFixture(fixture.Path, "for-each-ref", "--format=%(objectname)", "refs/heads/"+branch)
	}

	It("commits to a local repository without touching its files, index or HEAD", func(ctx SpecContext) {
		dir := checkout()
		before := gitFixture(dir, "status", "--porcelain=v2", "--branch")
		sha := start(ctx, local(dir))
		Expect(gitFixture(dir, "status", "--porcelain=v2", "--branch")).To(Equal(before))
		Expect(os.ReadFile(filepath.Join(dir, "README.md"))).To(BeEquivalentTo("dirty\n"))
		Expect(gitFixture(dir, "show", sha+":products/life.yaml")).To(Equal("one"))
		Expect(gitFixture(dir, "rev-parse", branch, branch+"^")).To(Equal(sha + "\n" + fixture.Main))
		Expect(filepath.Glob(filepath.Join(dir, ".git", "index-*"))).To(BeEmpty())
		Expect(remoteBranch()).To(BeEmpty())
	})

	It("refuses to move a branch a worktree has checked out", func(ctx SpecContext) {
		dir := checkout()
		draft := local(dir)
		sha := start(ctx, draft)
		gitFixture(dir, "worktree", "add", "-q", filepath.Join(fixture.Root, "linked"), branch)
		_, err := draft.Commit(ctx, edit(sha, "two\n"))
		Expect(err).To(MatchError(git.ErrBranchCheckedOut))
		Expect(draft.State(ctx, base())).To(HaveField("CheckedOut", filepath.Join(fixture.Root, "linked")))
		Expect(draft.Head(ctx)).To(Equal(sha))
	})

	It("names a base commit the local repository lacks", func(ctx SpecContext) {
		dir := checkout()
		missing := fixture.commitOn(fixtureCommit{Branch: "main", Path: "later.txt", Content: "x\n", Message: "later"})
		err := local(dir).Create(ctx, git.Ref{Name: "main", SHA: missing, Kind: git.RefBranch})
		Expect(err).To(MatchError(git.ErrRevisionNotFound))
	})

	for name, open := range map[string]func() git.Draft{
		"local repository": func() git.Draft { return local(checkout()) },
		"cache mirror":     mirrored,
		"cache mirror of a file remote": func() git.Draft {
			return git.Draft{Cache: &git.Cache{Root: fixtureTempDir()}, Repository: newRepository(fixture.FileURL(), git.Auth{}), Branch: branch}
		},
	} {
		Describe("in a "+name, func() {
			It("lets one of two writers at the same commit win", func(ctx SpecContext) {
				draft := open()
				sha := start(ctx, draft)
				_, err := draft.Commit(ctx, edit(fixture.Main, "stale\n"))
				Expect(err).To(MatchError(git.ErrDraftMoved))
				Expect(draft.Head(ctx)).To(Equal(sha))
				Expect(draft.Create(ctx, base())).To(MatchError(git.ErrBranchExists))
				Expect(draft.ListDrafts(ctx, "drafts/ada/")).To(HaveExactElements(And(HaveField("Name", branch), HaveField("SHA", sha))))
				Expect(draft.ListDrafts(ctx, "drafts/bob/")).To(BeEmpty())
			})

			It("reports unpushed commits and pushes them on demand", func(ctx SpecContext) {
				draft := open()
				first := start(ctx, draft)
				state, err := draft.State(ctx, base())
				Expect(err).NotTo(HaveOccurred())
				Expect(state.Remote).To(BeEmpty())
				Expect([]int{state.Ahead, state.Unpushed}).To(Equal([]int{1, 1}))
				Expect(state.Changes).To(HaveExactElements(HaveField("Path", "products/life.yaml")))
				Expect(state.UnpushedChanges).To(Equal(state.Changes))
				if draft.Directory == "" {
					tree, err := draft.Cache.OpenTree(ctx, git.TreeOptions{Repository: draft.Repository, Revision: first})
					Expect(err).NotTo(HaveOccurred())
					Expect(tree.Close()).To(Succeed())
				}

				Expect(draft.Push(ctx, first)).To(Succeed())
				Expect(remoteBranch()).To(Equal(first))
				second, err := draft.Commit(ctx, edit(first, "two\n"))
				Expect(err).NotTo(HaveOccurred())
				state, err = draft.State(ctx, base())
				Expect(err).NotTo(HaveOccurred())
				Expect([]int{state.Ahead, state.Unpushed}).To(Equal([]int{2, 1}))
				Expect([]bool{state.Behind, state.Diverged}).To(Equal([]bool{false, false}))

				Expect(draft.Push(ctx, second)).To(Succeed())
				Expect(remoteBranch()).To(Equal(second))
			})

			It("squashes to one commit with the same tree and moves the pushed branch", func(ctx SpecContext) {
				draft := open()
				first := start(ctx, draft)
				Expect(draft.Push(ctx, first)).To(Succeed())
				second, err := draft.Commit(ctx, edit(first, "two\n"))
				Expect(err).NotTo(HaveOccurred())
				squashed, err := draft.Squash(ctx, git.DraftSquash{Base: base(), Expected: second, Message: "docs: specs", Author: fixtureSignature})
				Expect(err).NotTo(HaveOccurred())
				Expect(remoteBranch()).To(Equal(squashed))
				Expect(gitFixture(fixture.Path, "log", "--format=%H %s", fixture.Main+".."+branch)).To(Equal(squashed + " docs: specs"))
				Expect(gitFixture(fixture.Path, "show", branch+":products/life.yaml")).To(Equal("two"))
				Expect(draft.Head(ctx)).To(Equal(squashed))
			})

			It("refuses to push or squash over commits it lacks", func(ctx SpecContext) {
				draft := open()
				first := start(ctx, draft)
				Expect(draft.Push(ctx, first)).To(Succeed())
				theirs := pushTheirs(first)
				second, err := draft.Commit(ctx, edit(first, "two\n"))
				Expect(err).NotTo(HaveOccurred())
				Expect(draft.Push(ctx, second)).To(MatchError(git.ErrDraftDiverged))
				_, err = draft.Squash(ctx, git.DraftSquash{Base: base(), Expected: second, Message: "x", Author: fixtureSignature})
				Expect(err).To(MatchError(git.ErrDraftDiverged))
				Expect(remoteBranch()).To(Equal(theirs))
				state, err := draft.State(git.WithFreshRefs(ctx), base())
				Expect(err).NotTo(HaveOccurred())
				Expect(state.Diverged).To(BeTrue())
			})
		})
	}

	It("fast-forwards a mirrored draft to newer remote commits", func(ctx SpecContext) {
		draft := mirrored()
		first := start(ctx, draft)
		Expect(draft.Push(ctx, first)).To(Succeed())
		theirs := pushTheirs(first)
		state, err := draft.State(git.WithFreshRefs(ctx), base())
		Expect(err).NotTo(HaveOccurred())
		Expect(state.Behind).To(BeTrue())
		Expect(draft.FastForward(ctx)).To(Succeed())
		Expect(draft.Head(ctx)).To(Equal(theirs))
	})

	It("keeps an unpushed draft through maintenance and eviction, and evicts it once pushed", func(ctx SpecContext) {
		draft := mirrored()
		sha := start(ctx, draft)
		key := draft.Repository.URL.CacheKey()
		Expect(draft.Cache.Maintain(ctx, git.MaintainOptions{PinTTL: time.Nanosecond})).To(Succeed())
		Expect(draft.Head(ctx)).To(Equal(sha))
		tree, err := draft.Cache.OpenTree(ctx, git.TreeOptions{Repository: draft.Repository, Revision: sha})
		Expect(err).NotTo(HaveOccurred())
		Expect(tree.Close()).To(Succeed())
		Expect(draft.Cache.Inventory(ctx)).To(HaveExactElements(HaveField("Drafts", HaveExactElements(HaveField("SHA", sha)))))
		_, err = draft.Cache.Evict(ctx, git.EvictOptions{Owner: key})
		Expect(err).To(MatchError(git.ErrCacheBusy))
		Expect(draft.Push(ctx, sha)).To(Succeed())
		_, err = draft.Cache.Evict(ctx, git.EvictOptions{Owner: key})
		Expect(err).NotTo(HaveOccurred())
	})
})
