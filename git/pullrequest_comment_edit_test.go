package git_test

import (
	"errors"
	"net/http"

	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/commons-db/models"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("editing a pull request comment", func() {
	editor := func(api *fakeAPI, provider, apiPath string) git.PullRequestCommentEditor {
		GinkgoHelper()
		editor, ok := providerClient(provider, api.Server.URL+apiPath, nil).Provider.(git.PullRequestCommentEditor)
		Expect(ok).To(BeTrue())
		return editor
	}

	DescribeTable("rewrites the comment its activity ID names",
		func(ctx SpecContext, provider, apiPath, repo, id, request string, body map[string]any) {
			api := newFakeAPI(map[string]func(*http.Request) apiReply{request: reply(`{"id":1}`)})
			Expect(editor(api, provider, apiPath).EditPullRequestComment(ctx, repoURL(repo, provider), 5,
				git.PullRequestCommentEdit{ID: id, Body: "passed"})).To(Succeed())
			Expect(api.Calls()).To(HaveLen(1))
			Expect(api.Calls()[0].Body).To(Equal(body))
		},
		Entry("Azure DevOps", models.ConnectionTypeAzureDevops, "/acme", "https://dev.azure.com/acme/Platform/_git/rules", "thread:31:comment:1",
			"PATCH /acme/Platform/_apis/git/repositories/rules/pullrequests/5/threads/31/comments/1", map[string]any{"content": "passed"}),
		Entry("GitHub", models.ConnectionTypeGithub, "", "https://github.com/acme/rules", "/issues/5/comments:77",
			"PATCH /repos/acme/rules/issues/comments/77", map[string]any{"body": "passed"}),
		Entry("a GitHub review comment", models.ConnectionTypeGithub, "", "https://github.com/acme/rules", "/pulls/5/comments:78",
			"PATCH /repos/acme/rules/pulls/comments/78", map[string]any{"body": "passed"}),
		Entry("GitLab", models.ConnectionTypeGitlab, "", "https://gitlab.example.com/acme/rules", "note:901",
			"PUT /api/v4/projects/acme%2Frules/merge_requests/5/notes/901", map[string]any{"body": "passed"}),
	)

	DescribeTable("refuses an ID that names no comment of the pull request, before calling the API",
		func(ctx SpecContext, provider, apiPath, repo, id string) {
			api := newFakeAPI(nil)
			Expect(editor(api, provider, apiPath).EditPullRequestComment(ctx, repoURL(repo, provider), 5,
				git.PullRequestCommentEdit{ID: id, Body: "passed"})).To(MatchError(ContainSubstring("comment ID")))
			Expect(api.Calls()).To(BeEmpty())
		},
		Entry("an Azure ID without a comment", models.ConnectionTypeAzureDevops, "/acme", "https://dev.azure.com/acme/Platform/_git/rules", "thread:31"),
		Entry("an Azure ID with a path in it", models.ConnectionTypeAzureDevops, "/acme", "https://dev.azure.com/acme/Platform/_git/rules", "thread:31:comment:1/../2"),
		Entry("a GitHub event", models.ConnectionTypeGithub, "", "https://github.com/acme/rules", "event:77"),
		Entry("another GitHub pull request's comment", models.ConnectionTypeGithub, "", "https://github.com/acme/rules", "/issues/6/comments:77"),
		Entry("a GitLab ID that is not a number", models.ConnectionTypeGitlab, "", "https://gitlab.example.com/acme/rules", "note:x"),
	)

	It("keeps the provider's refusal", func(ctx SpecContext) {
		api := newFakeAPI(map[string]func(*http.Request) apiReply{
			"PATCH /repos/acme/rules/issues/comments/77": func(*http.Request) apiReply { return apiReply{Status: http.StatusForbidden, Body: `{}`} }})
		err := editor(api, models.ConnectionTypeGithub, "").EditPullRequestComment(ctx, repoURL("https://github.com/acme/rules", ""), 5,
			git.PullRequestCommentEdit{ID: "/issues/5/comments:77", Body: "passed"})
		var refused *git.APIError
		Expect(errors.As(err, &refused)).To(BeTrue())
		Expect(refused.StatusCode).To(Equal(http.StatusForbidden))
	})
})
