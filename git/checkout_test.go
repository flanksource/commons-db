package git_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/flanksource/commons-db/git"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Checkout reads", func() {
	It("reports the root, HEAD, origin, changed paths and fingerprint of one status read", func(ctx SpecContext) {
		fixture := newBareRepo("checkout")
		work := fixture.work()
		writeFixtureFile(work, ".gitignore", "scratch/\n")
		writeFixtureFile(work, "scratch/ignored.txt", "ignored\n")
		writeFixtureFile(work, "pkg/untracked.go", "package pkg\n")
		writeFixtureFile(work, "README.md", "edited\n")
		gitFixture(work, "mv", "feature.txt", "pkg/moved.txt")
		gitFixture(work, "remote", "add", "origin", fixture.FileURL())

		checkout, err := git.ReadCheckout(ctx, filepath.Join(work, "pkg"))
		Expect(err).NotTo(HaveOccurred())
		fingerprint, err := git.WorktreeFingerprint(ctx, work)
		Expect(err).NotTo(HaveOccurred())
		Expect(checkout).To(Equal(git.Checkout{
			Root:        work,
			Head:        fixture.Feature,
			Origin:      fixture.FileURL(),
			Changes:     []string{".gitignore", "README.md", "feature.txt", "pkg/moved.txt", "pkg/untracked.go"},
			Visible:     checkout.Visible,
			Fingerprint: fingerprint,
		}), "a rename reports both paths; an ignored file is no change")
		Expect(map[string]bool{
			"pkg/untracked.go":    checkout.Visible.Contains(filepath.Join(work, "pkg", "untracked.go")),
			"pkg/moved.txt":       checkout.Visible.Contains(filepath.Join(work, "pkg", "moved.txt")),
			"README.md, above it": checkout.Visible.Contains(filepath.Join(work, "README.md")),
		}).To(Equal(map[string]bool{"pkg/untracked.go": true, "pkg/moved.txt": true, "README.md, above it": false}),
			"the visible paths are the ones beneath the directory read")
	})

	It("keeps a file the user's global excludesFile ignores out of the changes and the fingerprint", func(ctx SpecContext) {
		fixture := newBareRepo("checkout-global-ignore")
		global := fixtureTempDir()
		writeFixtureFile(global, "ignore", "*.swp\n")
		writeFixtureFile(global, "config", "[core]\n\texcludesFile = "+filepath.Join(global, "ignore")+"\n")
		GinkgoT().Setenv("GIT_CONFIG_GLOBAL", filepath.Join(global, "config"))
		before, err := git.ReadCheckout(ctx, fixture.work())
		Expect(err).NotTo(HaveOccurred())
		writeFixtureFile(fixture.work(), "notes.swp", "scratch\n")
		after, err := git.ReadCheckout(ctx, fixture.work())
		Expect(err).NotTo(HaveOccurred())
		Expect(after.Changes).To(BeEmpty())
		Expect(after.Fingerprint).To(Equal(before.Fingerprint))
		fingerprint, err := git.WorktreeFingerprint(ctx, fixture.work())
		Expect(err).NotTo(HaveOccurred())
		Expect(fingerprint).To(Equal(after.Fingerprint), "WorktreeFingerprint applies the same ignore rules")
	})

	DescribeTable("reports whether a directory holds a change",
		func(ctx SpecContext, change func(work string), directory string, changed bool) {
			fixture := newBareRepo("checkout-under")
			writeFixtureFile(fixture.work(), "lib/lib.go", "package lib\n")
			writeFixtureFile(fixture.work(), "library/library.go", "package library\n")
			gitFixture(fixture.work(), "add", "-A")
			gitFixture(fixture.work(), "commit", "-q", "-m", "packages")
			change(fixture.work())
			checkout, err := git.ReadCheckout(ctx, fixture.work())
			Expect(err).NotTo(HaveOccurred())
			Expect(checkout.ChangedUnder(filepath.Join(fixture.work(), directory))).To(Equal(changed))
		},
		Entry("an edited file in it", func(work string) { writeFixtureFile(work, "lib/lib.go", "package lib\n// edited\n") }, "lib", true),
		Entry("an untracked file in it", func(work string) { writeFixtureFile(work, "lib/new.go", "package lib\n") }, "lib", true),
		Entry("a file removed from it", func(work string) { Expect(os.Remove(filepath.Join(work, "lib", "lib.go"))).To(Succeed()) }, "lib", true),
		Entry("a change only in a sibling whose name it prefixes", func(work string) {
			writeFixtureFile(work, "library/library.go", "package library\n// edited\n")
		}, "lib", false),
		Entry("a change above it", func(work string) { writeFixtureFile(work, "README.md", "edited\n") }, "lib", false),
		Entry("any change, for the root", func(work string) { writeFixtureFile(work, "lib/lib.go", "package lib\n// edited\n") }, ".", true),
	)

	It("reports no HEAD and no origin for a repository without commits", func(ctx SpecContext) {
		work := fixtureTempDir()
		gitFixture(work, "init", "-q", "-b", "main")
		checkout, err := git.ReadCheckout(ctx, work)
		Expect(err).NotTo(HaveOccurred())
		Expect([]string{checkout.Root, checkout.Head, checkout.Origin}).To(Equal([]string{work, "", ""}))
	})

	It("refuses a directory outside any repository with ErrNotRepository", func(ctx SpecContext) {
		_, err := git.ReadCheckout(ctx, GinkgoT().TempDir())
		Expect(errors.Is(err, git.ErrNotRepository)).To(BeTrue())
	})

	It("reads a file as one commit holds it, and reports one it does not hold as not existing", func(ctx SpecContext) {
		fixture := newBareRepo("committed-file")
		content, err := git.ReadCommittedFile(ctx, git.CommittedFileOptions{Directory: fixture.work(), Commit: fixture.First, Path: "README.md"})
		Expect(err).NotTo(HaveOccurred())
		Expect(string(content)).To(Equal("first\n"))
		_, err = git.ReadCommittedFile(ctx, git.CommittedFileOptions{Directory: fixture.work(), Commit: fixture.First, Path: "feature.txt"})
		Expect(errors.Is(err, fs.ErrNotExist)).To(BeTrue(), "%v", err)
		_, err = git.ReadCommittedFile(ctx, git.CommittedFileOptions{Directory: fixture.work(), Commit: "0123456789abcdef0123456789abcdef01234567", Path: "README.md"})
		Expect(err).To(HaveOccurred())
		Expect(errors.Is(err, fs.ErrNotExist)).To(BeFalse(), "a missing commit is a failure, not a missing file")
	})
})
