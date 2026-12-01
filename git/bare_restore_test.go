// Tests that a Bare commits paths back as they were at an earlier commit, on top of a later one,
// without a worktree.
package git_test

import (
	"github.com/flanksource/commons-db/git"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Bare.Restore", func() {
	var fixture bareRepo
	var bare *git.Bare
	BeforeEach(func() {
		fixture = newBareRepo("restored")
		bare = &git.Bare{Dir: fixture.Path}
	})

	It("commits on head with paths as they were at base, removing those base didn't have", func(ctx SpecContext) {
		commit, err := bare.Restore(ctx, git.RestoreOptions{
			Head: fixture.Feature, Base: fixture.First, Paths: []string{"README.md", "feature.txt"},
			Message: "Leave out README.md, feature.txt", Author: git.Signature{Name: "gavel", Email: "gavel@example.test"},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(gitFixture(fixture.Path, "rev-parse", commit+"^")).To(Equal(fixture.Feature))
		Expect(gitFixture(fixture.Path, "show", commit+":README.md")).To(Equal("first"))
		Expect(gitFixture(fixture.Path, "ls-tree", "--name-only", commit)).To(Equal("README.md"))
		Expect(gitFixture(fixture.Path, "log", "-1", "--format=%an <%ae>|%cn <%ce>|%s", commit)).
			To(Equal("gavel <gavel@example.test>|gavel <gavel@example.test>|Leave out README.md, feature.txt"))
	})

	It("moves no ref", func(ctx SpecContext) {
		before := gitFixture(fixture.Path, "for-each-ref")
		_, err := bare.Restore(ctx, git.RestoreOptions{Head: fixture.Feature, Base: fixture.First, Paths: []string{"feature.txt"},
			Message: "Leave out feature.txt", Author: git.Signature{Name: "gavel", Email: "gavel@example.test"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(gitFixture(fixture.Path, "for-each-ref")).To(Equal(before))
	})

	It("needs paths, a message and an author", func(ctx SpecContext) {
		author := git.Signature{Name: "gavel", Email: "gavel@example.test"}
		for _, options := range []git.RestoreOptions{
			{Head: fixture.Feature, Base: fixture.First, Message: "m", Author: author},
			{Head: fixture.Feature, Base: fixture.First, Paths: []string{"feature.txt"}, Author: author},
			{Head: fixture.Feature, Base: fixture.First, Paths: []string{"feature.txt"}, Message: "m"},
		} {
			_, err := bare.Restore(ctx, options)
			Expect(err).To(HaveOccurred(), "%+v", options)
		}
	})
})
