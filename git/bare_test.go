// Tests Bare's reads and ref writes on a bare repository a server keeps on disk.
package git_test

import (
	"github.com/flanksource/commons-db/git"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Bare", func() {
	var fixture bareRepo
	var bare *git.Bare
	BeforeEach(func() {
		fixture = newBareRepo("served")
		bare = &git.Bare{Dir: fixture.Path}
	})

	It("resolves a revision to its commit", func(ctx SpecContext) {
		Expect(bare.Resolve(ctx, "main")).To(Equal(fixture.Main))
		Expect(bare.Resolve(ctx, "refs/heads/feature")).To(Equal(fixture.Feature))
		Expect(bare.Resolve(ctx, "v1")).To(Equal(fixture.First), "an annotated tag resolves to its commit")
	})

	It("says a revision resolves to no commit", func(ctx SpecContext) {
		_, err := bare.Resolve(ctx, "refs/heads/missing")
		Expect(err).To(MatchError(git.ErrRevisionNotFound))
		Expect(err).To(MatchError(ContainSubstring("refs/heads/missing")))
	})

	It("refuses a revision git would read as an option", func(ctx SpecContext) {
		_, err := bare.Resolve(ctx, "--all")
		Expect(err).To(MatchError(ContainSubstring(`must not begin with "-"`)))
	})

	It("names its default branch and lists its branches", func(ctx SpecContext) {
		Expect(bare.DefaultBranch(ctx)).To(Equal("main"))
		Expect(bare.Branches(ctx)).To(Equal([]string{"feature", "main"}))
	})

	It("lists the branches matching a pattern that contain a commit, with their tips", func(ctx SpecContext) {
		gitFixture(fixture.Path, "branch", "run/one", fixture.Feature)
		gitFixture(fixture.Path, "branch", "run/two", fixture.First)
		refs, err := bare.BranchesContaining(ctx, fixture.Main, "refs/heads/run/*")
		Expect(err).NotTo(HaveOccurred())
		Expect(refs).To(Equal([]git.Ref{{Name: "run/one", FullName: "refs/heads/run/one", SHA: fixture.Feature, Kind: git.RefBranch}}))
	})

	It("lists the subjects of the commits in a range, oldest first", func(ctx SpecContext) {
		Expect(bare.Subjects(ctx, fixture.First, fixture.Feature)).To(Equal([]string{"second", "feature"}))
		Expect(bare.Subjects(ctx, fixture.Feature, fixture.Feature)).To(BeEmpty())
	})

	It("finds where two commits' histories meet, and whether one is the other's ancestor", func(ctx SpecContext) {
		Expect(bare.MergeBase(ctx, "refs/heads/main", fixture.Feature)).To(Equal(fixture.Main))
		Expect(bare.IsAncestor(ctx, fixture.First, fixture.Feature)).To(BeTrue())
		Expect(bare.IsAncestor(ctx, fixture.Feature, fixture.Main)).To(BeFalse())
	})

	It("says an ancestry check of a commit it doesn't have failed, rather than answering no", func(ctx SpecContext) {
		_, err := bare.IsAncestor(ctx, "0123456789012345678901234567890123456789", fixture.Main)
		Expect(err).To(MatchError(ContainSubstring("0123456789012345678901234567890123456789")))
	})

	It("lists the paths a range changed", func(ctx SpecContext) {
		Expect(bare.ChangedPaths(ctx, fixture.First, fixture.Feature)).To(Equal([]string{"README.md", "feature.txt"}))
	})

	It("puts a ref at a commit and deletes it", func(ctx SpecContext) {
		Expect(bare.UpdateRef(ctx, "refs/heads/run", fixture.First)).To(Succeed())
		Expect(bare.Resolve(ctx, "refs/heads/run")).To(Equal(fixture.First))
		Expect(bare.DeleteRef(ctx, "refs/heads/run")).To(Succeed())
		_, err := bare.Resolve(ctx, "refs/heads/run")
		Expect(err).To(MatchError(git.ErrRevisionNotFound))
	})
})
