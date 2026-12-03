package git

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("checkGitVersion", func() {
	const ubuntu2204 = "git version 2.34.1\n"

	It("accepts the Ubuntu 22.04 git for the commands every operation runs", func() {
		Expect(checkGitVersion([]byte(ubuntu2204), gitBaseline)).To(Succeed())
	})

	DescribeTable("refuses a git older than a feature needs, naming the feature",
		func(feature gitFeature, want string) {
			Expect(checkGitVersion([]byte(ubuntu2204), feature)).To(MatchError(want))
		},
		Entry("blame of a revision against supplied contents", gitBlameRevisionContents,
			"git 2.34 is too old for blame --contents with a revision: >= 2.42 is required"),
		Entry("cat-file --batch-command -Z", gitCatFileBatchCommand,
			"git 2.34 is too old for cat-file --batch-command -Z: >= 2.38 is required"),
		Entry("merge-tree --write-tree --name-only", gitMergeTreeNameOnly,
			"git 2.34 is too old for merge-tree --write-tree --name-only: >= 2.40 is required"),
		Entry("worktree list -z", gitWorktreeListNUL,
			"git 2.34 is too old for worktree list --porcelain -z: >= 2.36 is required"),
	)

	DescribeTable("compares major before minor",
		func(output string, ok bool) {
			err := checkGitVersion([]byte(output), gitBlameRevisionContents)
			if ok {
				Expect(err).NotTo(HaveOccurred())
			} else {
				Expect(err).To(HaveOccurred())
			}
		},
		Entry("the exact minimum", "git version 2.42.0", true),
		Entry("a later major with a lower minor", "git version 3.1.0", true),
		Entry("an Apple git suffix", "git version 2.50.1 (Apple Git-155)", true),
		Entry("an earlier major with a higher minor", "git version 1.99.0", false),
	)

	It("recommends the newest gated feature's release", func() {
		major, minor, feature := RecommendedVersion()
		Expect([]any{major, minor, feature}).To(Equal([]any{2, 42, "blame --contents with a revision"}))
	})

	It("fails on output that names no version", func() {
		Expect(checkGitVersion([]byte("not git"), gitBaseline)).To(MatchError(`cannot read git version from "not git"`))
	})
})
