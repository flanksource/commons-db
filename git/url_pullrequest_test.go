package git_test

import (
	"github.com/flanksource/commons-db/git"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Pull request web URLs", func() {
	const number = 412
	DescribeTable("RepoURL.PullRequestURL links the provider's pull request page", func(raw, hint, expected string) {
		repo, err := git.ParseRepoURL(raw, hint)
		Expect(err).NotTo(HaveOccurred())
		Expect(repo.PullRequestURL(number)).To(Equal(expected))
	},
		Entry("GitHub", "git@github.com:acme/rules.git", "", "https://github.com/acme/rules/pull/412"),
		Entry("GitLab", "ssh://git@gitlab.example.test:2222/acme/platform/rules.git", "gitlab", "https://gitlab.example.test/acme/platform/rules/-/merge_requests/412"),
		Entry("Azure HTTPS", "https://bot@dev.azure.com/acme/Platform/_git/rules", "", "https://dev.azure.com/acme/Platform/_git/rules/pullrequest/412"),
		Entry("Azure SSH", "git@ssh.dev.azure.com:v3/acme/Platform/rules", "", "https://dev.azure.com/acme/Platform/_git/rules/pullrequest/412"),
		Entry("Azure legacy", "https://acme.visualstudio.com/Platform/_git/rules", "", "https://acme.visualstudio.com/Platform/_git/rules/pullrequest/412"),
	)

	DescribeTable("ParsePullRequestURL reads the repository and number back", func(raw, owner, project, name string) {
		repo, n, err := git.ParsePullRequestURL(raw, "")
		Expect(err).NotTo(HaveOccurred())
		Expect([]any{repo.Owner, repo.Project, repo.Name, n}).To(Equal([]any{owner, project, name, number}))
	},
		Entry("Azure", "https://dev.azure.com/acme/Platform/_git/rules/pullrequest/412", "acme", "Platform", "rules"),
		Entry("Azure legacy with collection", "https://acme.visualstudio.com/DefaultCollection/Platform/_git/rules/pullrequest/412/", "acme", "Platform", "rules"),
		Entry("GitHub", "https://github.com/acme/rules/pull/412", "acme", "", "rules"),
		Entry("GitLab", "https://gitlab.com/acme/platform/rules/-/merge_requests/412", "acme/platform", "", "rules"),
	)

	It("refuses a URL that names no pull request, and a host with no pull request view", func() {
		_, _, err := git.ParsePullRequestURL("https://dev.azure.com/acme/Platform/_git/rules", "")
		Expect(err).To(MatchError(ContainSubstring("is not a pull request URL")))
		_, _, err = git.ParsePullRequestURL("https://git.example.test/acme/rules/pull/3", "")
		Expect(err).To(MatchError(git.ErrNoPullRequestView))
		repo, err := git.ParseRepoURL("https://github.com/acme/rules", "")
		Expect(err).NotTo(HaveOccurred())
		_, err = repo.PullRequestURL(0)
		Expect(err).To(MatchError(ContainSubstring("must be positive")))
	})
})
