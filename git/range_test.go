package git_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/git"
)

var _ = Describe("ParseRange", func() {
	DescribeTable("reads a revision range",
		func(revision string, expected git.Range) {
			parsed, ranged, err := git.ParseRange(revision)
			Expect(err).ToNot(HaveOccurred())
			Expect(ranged).To(BeTrue())
			Expect(parsed).To(Equal(expected))
		},
		Entry("three dots diff from the merge base", "main...feature", git.Range{Base: "main", Head: "feature", ThreeDot: true}),
		Entry("two dots diff from the base itself", "main..feature", git.Range{Base: "main", Head: "feature"}),
		Entry("an empty side is left for the caller to default", "...feature", git.Range{Head: "feature", ThreeDot: true}),
	)

	It("reports a single revision as no range", func() {
		parsed, ranged, err := git.ParseRange("refs/heads/main")
		Expect(err).ToNot(HaveOccurred())
		Expect(ranged).To(BeFalse())
		Expect(parsed).To(Equal(git.Range{}))
	})

	It("refuses a range whose side is itself a range", func() {
		_, _, err := git.ParseRange("a..b..c")
		Expect(err).To(MatchError(ContainSubstring(`"a..b..c"`)))
	})
})

var _ = Describe("PullRequest.Range", func() {
	const head = "0123456789abcdef0123456789abcdef01234567"

	It("diffs the head from its merge base with the base branch", func() {
		Expect(git.PullRequest{Number: 7, Base: "main", HeadSHA: head}.Range()).
			To(Equal(git.Range{Base: "refs/heads/main", Head: head, ThreeDot: true}))
	})

	It("refuses a pull request that names no head commit", func() {
		_, err := git.PullRequest{Number: 7, Base: "main"}.Range()
		Expect(err).To(MatchError(ContainSubstring("#7")))
	})

	It("refuses a pull request that names no base branch", func() {
		_, err := git.PullRequest{Number: 7, HeadSHA: head}.Range()
		Expect(err).To(MatchError(ContainSubstring("#7")))
	})
})
