package git_test

import (
	"context"
	"net/http"

	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/commons-db/models"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = DescribeTable("reads labels attached to a hosted pull request",
	func(ctx SpecContext, kind, apiPrefix, cloneURL, path, payload string) {
		api := newFakeAPI(map[string]func(*http.Request) apiReply{"GET " + path: reply(payload)})
		provider := providerClient(kind, api.Server.URL+apiPrefix, nil).Provider
		reader, ok := provider.(interface {
			PullRequestLabels(context.Context, git.RepoURL, int) ([]string, error)
		})
		Expect(ok).To(BeTrue())
		labels, err := reader.PullRequestLabels(ctx, repoURL(cloneURL, kind), 42)
		Expect(err).NotTo(HaveOccurred())
		Expect(labels).To(Equal([]string{"ready", "skip-oipa-tests"}))
	},
	Entry("GitHub", models.ConnectionTypeGithub, "", "https://github.com/acme/rules", "/repos/acme/rules/pulls/42",
		`{"labels":[{"name":"ready"},{"name":"skip-oipa-tests"}]}`),
	Entry("GitLab", models.ConnectionTypeGitlab, "", "https://gitlab.example.com/acme/rules", "/api/v4/projects/acme%2Frules/merge_requests/42",
		`{"labels":["ready","skip-oipa-tests"]}`),
	Entry("Azure DevOps", models.ConnectionTypeAzureDevops, "/acme", "https://dev.azure.com/acme/Platform/_git/rules",
		"/acme/Platform/_apis/git/repositories/rules/pullrequests/42/labels", `{"count":2,"value":[{"name":"ready"},{"name":"skip-oipa-tests"}]}`),
)
