package git_test

import (
	"os"
	"path/filepath"

	"github.com/flanksource/commons-db/git"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// pruneRepo is a repository on main (one commit) with branch topic one commit
// ahead of main; topic's commit is held by no other ref until a spec adds one.
type pruneRepo struct {
	Dir, Base, Topic string
}

func newPruneRepo() pruneRepo {
	GinkgoHelper()
	dir := filepath.Join(fixtureTempDir(), "repo")
	Expect(os.MkdirAll(dir, 0o755)).To(Succeed())
	gitFixture(dir, "init", "-q", "-b", "main")
	writeFixtureFile(dir, "base.txt", "base\n")
	gitFixture(dir, "add", "-A")
	gitFixture(dir, "commit", "-q", "-m", "base")
	base := gitFixture(dir, "rev-parse", "HEAD")
	gitFixture(dir, "switch", "-q", "-c", "topic")
	writeFixtureFile(dir, "topic.txt", "topic\n")
	gitFixture(dir, "add", "-A")
	gitFixture(dir, "commit", "-q", "-m", "topic")
	topic := gitFixture(dir, "rev-parse", "HEAD")
	gitFixture(dir, "switch", "-q", "main")
	gitFixture(dir, "config", "branch.topic.remote", "origin")
	gitFixture(dir, "config", "branch.topic.merge", "refs/heads/topic")
	return pruneRepo{Dir: dir, Base: base, Topic: topic}
}

func (r pruneRepo) hasRef(ref string) bool {
	GinkgoHelper()
	return gitFixture(r.Dir, "for-each-ref", "--format=%(refname)", ref) == ref
}

var _ = Describe("PruneBranch", func() {
	prune := func(ctx SpecContext, repo pruneRepo, branch string) git.PruneResult {
		GinkgoHelper()
		result, err := git.PruneBranch(ctx, git.PruneBranchOptions{Repository: repo.Dir, Branch: branch})
		Expect(err).NotTo(HaveOccurred())
		return result
	}

	DescribeTable("deletes a branch, with its config, once another ref holds every commit",
		func(ctx SpecContext, hold func(pruneRepo)) {
			repo := newPruneRepo()
			hold(repo)
			Expect(prune(ctx, repo, "topic")).To(Equal(git.PruneResult{Removed: true}))
			Expect(repo.hasRef("refs/heads/topic")).To(BeFalse())
			Expect(gitFixture(repo.Dir, "config", "--local", "--list", "--name-only")).NotTo(ContainSubstring("branch.topic."))
		},
		Entry("main fast-forwarded onto it (a promoted or landed branch)", func(r pruneRepo) { gitFixture(r.Dir, "merge", "-q", "--ff-only", "topic") }),
		Entry("its pushed remote-tracking branch (a rebased PR)", func(r pruneRepo) { gitFixture(r.Dir, "update-ref", "refs/remotes/origin/topic", r.Topic) }),
		Entry("a tag", func(r pruneRepo) { gitFixture(r.Dir, "tag", "kept", r.Topic) }),
	)

	It("keeps a branch holding a commit no other ref reaches, and says how many", func(ctx SpecContext) {
		repo := newPruneRepo()
		Expect(prune(ctx, repo, "topic")).To(Equal(git.PruneResult{Reason: "1 commits are on no other branch, remote-tracking branch or tag"}))
		Expect(repo.hasRef("refs/heads/topic")).To(BeTrue())
	})

	It("keeps a branch a worktree has checked out even when its commits are held elsewhere", func(ctx SpecContext) {
		repo := newPruneRepo()
		gitFixture(repo.Dir, "tag", "kept", repo.Topic)
		gitFixture(repo.Dir, "switch", "-q", "topic")
		Expect(prune(ctx, repo, "topic")).To(Equal(git.PruneResult{Reason: "topic is checked out in " + repo.Dir}))
		Expect(repo.hasRef("refs/heads/topic")).To(BeTrue())
	})

	It("reports a branch that does not exist without error", func(ctx SpecContext) {
		repo := newPruneRepo()
		Expect(prune(ctx, repo, "absent")).To(Equal(git.PruneResult{Reason: repo.Dir + " has no branch absent"}))
	})

	It("reports a missing branch when only branches below its name exist", func(ctx SpecContext) {
		repo := newPruneRepo()
		gitFixture(repo.Dir, "branch", "feature/child", "main")
		Expect(prune(ctx, repo, "feature")).To(Equal(git.PruneResult{Reason: repo.Dir + " has no branch feature"}))
		Expect(repo.hasRef("refs/heads/feature/child")).To(BeTrue())
	})

	It("never prunes a symbolic branch, nor the branch it points at", func(ctx SpecContext) {
		repo := newPruneRepo()
		gitFixture(repo.Dir, "symbolic-ref", "refs/heads/alias", "refs/heads/main")
		Expect(prune(ctx, repo, "alias")).To(Equal(git.PruneResult{Reason: "alias is a symbolic ref to refs/heads/main"}))
		Expect(repo.hasRef("refs/heads/main")).To(BeTrue())
		Expect(repo.hasRef("refs/heads/alias")).To(BeTrue())
	})

	It("does not count a symbolic ref to the branch as a holder of its commits", func(ctx SpecContext) {
		repo := newPruneRepo()
		gitFixture(repo.Dir, "symbolic-ref", "refs/heads/alias", "refs/heads/topic")
		Expect(prune(ctx, repo, "topic")).To(Equal(git.PruneResult{Reason: "1 commits are on no other branch, remote-tracking branch or tag"}))
		Expect(repo.hasRef("refs/heads/topic")).To(BeTrue())
	})

	It("keeps another branch's config when its name merely extends the pruned branch's", func(ctx SpecContext) {
		repo := newPruneRepo()
		gitFixture(repo.Dir, "branch", "a", "main")
		gitFixture(repo.Dir, "config", "branch.a.b.merge", "refs/heads/a.b")
		Expect(prune(ctx, repo, "a")).To(Equal(git.PruneResult{Removed: true}))
		Expect(gitFixture(repo.Dir, "config", "--local", "branch.a.b.merge")).To(Equal("refs/heads/a.b"))
	})

	It("refuses a name git would read as an option", func(ctx SpecContext) {
		_, err := git.PruneBranch(ctx, git.PruneBranchOptions{Repository: newPruneRepo().Dir, Branch: "-D"})
		Expect(err).To(MatchError(ContainSubstring(`must not begin with "-"`)))
	})
})

var _ = Describe("PruneWorktree", func() {
	addWorktree := func(repo pruneRepo, args ...string) string {
		GinkgoHelper()
		path := filepath.Join(fixtureTempDir(), "linked")
		gitFixture(repo.Dir, append([]string{"worktree", "add", "-q", path}, args...)...)
		return path
	}
	prune := func(ctx SpecContext, repo pruneRepo, path string, branch bool) git.WorktreePruneResult {
		GinkgoHelper()
		result, err := git.PruneWorktree(ctx, git.PruneWorktreeOptions{Repository: repo.Dir, Path: path, Branch: branch})
		Expect(err).NotTo(HaveOccurred())
		return result
	}

	It("removes a clean worktree and its branch once main holds the branch's commits", func(ctx SpecContext) {
		repo := newPruneRepo()
		path := addWorktree(repo, "topic")
		gitFixture(repo.Dir, "merge", "-q", "--ff-only", "topic")
		Expect(prune(ctx, repo, path, true)).To(Equal(git.WorktreePruneResult{Worktree: git.PruneResult{Removed: true}, Branch: git.PruneResult{Removed: true}}))
		Expect(path).NotTo(BeADirectory())
		Expect(repo.hasRef("refs/heads/topic")).To(BeFalse())
	})

	It("removes the worktree but keeps a branch whose commits nothing else holds", func(ctx SpecContext) {
		repo := newPruneRepo()
		path := addWorktree(repo, "topic")
		Expect(prune(ctx, repo, path, true)).To(Equal(git.WorktreePruneResult{
			Worktree: git.PruneResult{Removed: true},
			Branch:   git.PruneResult{Reason: "1 commits are on no other branch, remote-tracking branch or tag"},
		}))
		Expect(repo.hasRef("refs/heads/topic")).To(BeTrue())
	})

	It("keeps a worktree with an untracked file", func(ctx SpecContext) {
		repo := newPruneRepo()
		path := addWorktree(repo, "topic")
		writeFixtureFile(path, "scratch.txt", "work in progress\n")
		Expect(prune(ctx, repo, path, true).Worktree).To(Equal(git.PruneResult{Reason: path + " has 1 uncommitted or untracked paths"}))
		Expect(path).To(BeADirectory())
	})

	It("keeps a locked worktree", func(ctx SpecContext) {
		repo := newPruneRepo()
		path := addWorktree(repo, "topic")
		gitFixture(repo.Dir, "worktree", "lock", path)
		Expect(prune(ctx, repo, path, false).Worktree).To(Equal(git.PruneResult{Reason: path + " is locked"}))
	})

	It("keeps a detached worktree whose HEAD no ref holds, and removes one whose HEAD a ref holds", func(ctx SpecContext) {
		repo := newPruneRepo()
		path := addWorktree(repo, "--detach", repo.Topic)
		writeFixtureFile(path, "detached.txt", "detached\n")
		gitFixture(path, "add", "-A")
		gitFixture(path, "commit", "-q", "-m", "detached")
		Expect(prune(ctx, repo, path, true).Worktree).To(Equal(git.PruneResult{Reason: "1 commits are on no other branch, remote-tracking branch or tag"}))

		gitFixture(path, "switch", "-q", "--detach", repo.Base)
		Expect(prune(ctx, repo, path, true)).To(Equal(git.WorktreePruneResult{
			Worktree: git.PruneResult{Removed: true},
			Branch:   git.PruneResult{Reason: "the worktree had a detached HEAD"},
		}))
	})

	It("keeps a detached worktree whose HEAD is being updated, since a commit could land mid-removal", func(ctx SpecContext) {
		repo := newPruneRepo()
		path := addWorktree(repo, "--detach", repo.Base)
		lock := filepath.Join(gitFixture(path, "rev-parse", "--absolute-git-dir"), "HEAD.lock")
		writeFixtureFile(filepath.Dir(lock), "HEAD.lock", "")
		_, err := git.PruneWorktree(ctx, git.PruneWorktreeOptions{Repository: repo.Dir, Path: path})
		Expect(err).To(MatchError(ContainSubstring("cannot lock HEAD")))
		Expect(path).To(BeADirectory())
	})

	It("never removes the primary checkout or a path that is not a worktree", func(ctx SpecContext) {
		repo := newPruneRepo()
		Expect(prune(ctx, repo, repo.Dir, false).Worktree).To(Equal(git.PruneResult{Reason: repo.Dir + " is the primary checkout"}))
		elsewhere := fixtureTempDir()
		Expect(prune(ctx, repo, elsewhere, false).Worktree).To(Equal(git.PruneResult{Reason: elsewhere + " is not a worktree of " + repo.Dir}))
	})
})
