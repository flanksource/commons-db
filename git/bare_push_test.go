// Tests that a Bare creates a branch on a remote only where the remote has none, and moves one only
// from the commit the caller expects it at.
package git_test

import (
	"os"
	"path/filepath"

	"github.com/flanksource/commons-db/git"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Bare pushes", func() {
	var fixture bareRepo
	var remote *httpRemote
	var repo *git.Repository
	var mirror *git.Bare
	BeforeEach(func(ctx SpecContext) {
		fixture = newBareRepo("pushed")
		remote = newHTTPRemote(fixture.Root, false)
		repo = newRepository(remote.URL(fixture), git.Auth{Username: remote.User, Password: remote.Password})
		dir := filepath.Join(fixtureTempDir(), "pushed.git")
		var err error
		mirror, err = git.CloneMirror(ctx, dir, repo)
		Expect(err).NotTo(HaveOccurred())
	})

	It("creates a branch at a commit on the remote, without its credentials in argv", func(ctx SpecContext) {
		argvLog := argvRecorder()
		Expect(mirror.CreateBranch(ctx, repo, "gavel/run", fixture.First)).To(Succeed())
		Expect(gitFixture(fixture.Path, "rev-parse", "refs/heads/gavel/run")).To(Equal(fixture.First))
		argv, err := os.ReadFile(argvLog)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(argv)).To(ContainSubstring("push"))
		Expect(string(argv)).NotTo(ContainSubstring(remote.Password))
	})

	It("refuses to create a branch the remote has, even one created since the mirror was fetched", func(ctx SpecContext) {
		gitFixture(fixture.Path, "branch", "gavel/run", fixture.Main)
		err := mirror.CreateBranch(ctx, repo, "gavel/run", fixture.First)
		Expect(err).To(MatchError(git.ErrBranchExists))
		Expect(err).To(MatchError(ContainSubstring("gavel/run")))
		Expect(gitFixture(fixture.Path, "rev-parse", "refs/heads/gavel/run")).To(Equal(fixture.Main))
	})

	It("moves a branch on the remote from the commit it is at", func(ctx SpecContext) {
		Expect(mirror.MoveBranch(ctx, repo, "feature", fixture.Feature, fixture.First)).To(Succeed())
		Expect(gitFixture(fixture.Path, "rev-parse", "refs/heads/feature")).To(Equal(fixture.First))
	})

	It("refuses to move a branch that moved on the remote since", func(ctx SpecContext) {
		gitFixture(fixture.Path, "update-ref", "refs/heads/feature", fixture.Main)
		err := mirror.MoveBranch(ctx, repo, "feature", fixture.Feature, fixture.First)
		Expect(err).To(MatchError(ContainSubstring("feature")))
		Expect(gitFixture(fixture.Path, "rev-parse", "refs/heads/feature")).To(Equal(fixture.Main))
	})
})
