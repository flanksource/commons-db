// Tests that SyncDetached keeps a read-only working tree of a local repository at a commit: cloned
// whole on first use, then fetched, with symlinks as plain files and stale locks cleared.
package git_test

import (
	"context"
	"os"
	"path/filepath"

	"github.com/flanksource/commons-db/git"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("SyncDetached", func() {
	var fixture bareRepo
	var dir string
	BeforeEach(func() {
		fixture = newBareRepo("workspace-source")
		dir = filepath.Join(fixtureTempDir(), "workspaces", "repo")
		Expect(os.MkdirAll(filepath.Dir(dir), 0o755)).To(Succeed())
	})

	It("clones the repository and checks out a commit, detached", func(ctx SpecContext) {
		Expect(git.SyncDetached(ctx, dir, fixture.Path, fixture.First)).To(Succeed())
		Expect(os.ReadFile(filepath.Join(dir, "README.md"))).To(Equal([]byte("first\n")))
		Expect(gitFixture(dir, "rev-parse", "HEAD")).To(Equal(fixture.First))
		Expect(gitFixture(dir, "rev-parse", "--abbrev-ref", "HEAD")).To(Equal("HEAD"), "detached")
	})

	It("checks a symlink out as a plain file holding its target", func(ctx SpecContext) {
		work := filepath.Join(fixture.Root, "work")
		Expect(os.Symlink("/etc/passwd", filepath.Join(work, "escape"))).To(Succeed())
		gitFixture(work, "add", "-A")
		gitFixture(work, "commit", "-q", "-m", "a symlink")
		gitFixture(work, "push", "-q", fixture.Path, "HEAD:refs/heads/feature")
		head := gitFixture(fixture.Path, "rev-parse", "refs/heads/feature")

		Expect(git.SyncDetached(ctx, dir, fixture.Path, head)).To(Succeed())
		info, err := os.Lstat(filepath.Join(dir, "escape"))
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Mode().IsRegular()).To(BeTrue())
		Expect(os.ReadFile(filepath.Join(dir, "escape"))).To(Equal([]byte("/etc/passwd")))
	})

	It("moves an existing working tree to a newer commit, past a stale lock and local edits", func(ctx SpecContext) {
		Expect(git.SyncDetached(ctx, dir, fixture.Path, fixture.First)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, ".git", "index.lock"), nil, 0o644)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, "README.md"), []byte("edited\n"), 0o644)).To(Succeed())
		gitFixture(fixture.Path, "branch", "later", fixture.Feature)

		Expect(git.SyncDetached(ctx, dir, fixture.Path, fixture.Feature)).To(Succeed())
		Expect(gitFixture(dir, "rev-parse", "HEAD")).To(Equal(fixture.Feature))
		Expect(os.ReadFile(filepath.Join(dir, "README.md"))).To(Equal([]byte("second\n")))
		Expect(filepath.Join(dir, "feature.txt")).To(BeAnExistingFile())
	})

	It("leaves nothing behind when the first clone is cut off", func(ctx SpecContext) {
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		Expect(git.SyncDetached(cancelled, dir, fixture.Path, fixture.First)).NotTo(Succeed())
		entries, err := os.ReadDir(filepath.Dir(dir))
		Expect(err).NotTo(HaveOccurred())
		Expect(entries).To(BeEmpty())
	})
})
