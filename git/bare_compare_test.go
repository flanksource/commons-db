// Tests a Bare's comparisons of two commits: the files and lines a range changed, how far apart two
// commits are, and a range's footprint.
package git_test

import (
	"os"
	"path/filepath"

	"github.com/flanksource/commons-db/git"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Bare comparisons", func() {
	var fixture bareRepo
	var bare *git.Bare
	BeforeEach(func() {
		fixture = newBareRepo("compared")
		bare = &git.Bare{Dir: fixture.Path}
	})

	It("lists the files a range changed with their added and deleted lines", func(ctx SpecContext) {
		changes, err := bare.ChangedFiles(ctx, fixture.First, fixture.Feature)
		Expect(err).NotTo(HaveOccurred())
		Expect(changes).To(HaveLen(2))
		Expect(changes[0].Path).To(Equal("README.md"))
		Expect(changes[0].Status).To(Equal(git.FileModified))
		Expect([]int{changes[0].Adds, changes[0].Dels}).To(Equal([]int{1, 1}))
		Expect(changes[1].Path).To(Equal("feature.txt"))
		Expect(changes[1].Status).To(Equal(git.FileAdded))
		Expect([]int{changes[1].Adds, changes[1].Dels}).To(Equal([]int{1, 0}))
	})

	It("reports a renamed file once, from its old path, and a binary file without line counts", func(ctx SpecContext) {
		work := filepath.Join(fixture.Root, "work")
		gitFixture(work, "mv", "feature.txt", "renamed.txt")
		Expect(os.WriteFile(filepath.Join(work, "image.bin"), []byte{0, 1, 2, 0, 255}, 0o644)).To(Succeed())
		gitFixture(work, "add", "-A")
		gitFixture(work, "commit", "-q", "-m", "rename and add an image")
		gitFixture(work, "push", "-q", fixture.Path, "HEAD:refs/heads/feature")
		head := gitFixture(fixture.Path, "rev-parse", "refs/heads/feature")

		changes, err := bare.ChangedFiles(ctx, fixture.Feature, head)
		Expect(err).NotTo(HaveOccurred())
		Expect(changes).To(HaveLen(2))
		Expect(changes[0].Path).To(Equal("image.bin"))
		Expect(changes[0].Binary).To(BeTrue())
		Expect([]int{changes[0].Adds, changes[0].Dels}).To(Equal([]int{0, 0}))
		Expect(changes[1].Path).To(Equal("renamed.txt"))
		Expect(changes[1].OldPath).To(Equal("feature.txt"))
		Expect(changes[1].Status).To(Equal(git.FileRenamed))
	})

	It("counts how far two commits are apart and finds where they meet", func(ctx SpecContext) {
		Expect(bare.Compare(ctx, fixture.Main, fixture.Feature)).To(Equal(git.Comparison{Ahead: 1, Behind: 0, MergeBase: fixture.Main}))
		Expect(bare.Compare(ctx, fixture.Feature, fixture.First)).To(Equal(git.Comparison{Ahead: 0, Behind: 2, MergeBase: fixture.First}))
	})

	It("measures a range's commits, files and lines", func(ctx SpecContext) {
		Expect(bare.RangeStat(ctx, fixture.First, fixture.Feature)).To(Equal(git.RangeStat{Commits: 2, Files: 2, Adds: 2, Dels: 1}))
	})
})
