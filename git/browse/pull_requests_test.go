package browse_test

import (
	"context"
	"time"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/commons-db/git/browse"
	"github.com/flanksource/commons-db/git/pullrequests/pullrequeststest"
	"github.com/flanksource/commons-db/models"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Pull requests of a repository", func() {
	const url = "https://git.example.test/acme/rules.git"
	connection := models.Connection{Name: "rules", Type: models.ConnectionTypeGit, URL: url}
	browser := func(provider git.Provider) *browse.Service {
		GinkgoHelper()
		service, err := browse.New(browse.Options{Cache: &git.Cache{Root: GinkgoT().TempDir()},
			Client: func(ctx context.Context, _ string) (*git.Client, models.Connection, error) {
				client, err := git.FromConnection(dbcontext.NewContext(ctx), connection)
				if err == nil && provider != nil {
					client.Provider = provider
				}
				return client, connection, err
			}})
		Expect(err).NotTo(HaveOccurred())
		return service
	}

	It("describes each head and names the repository of a fork's", func(ctx SpecContext) {
		updated := time.Date(2026, 12, 2, 9, 30, 0, 0, time.UTC)
		provider := pullrequeststest.NewProvider()
		provider.Set(git.PullRequest{Number: 7, Title: "Queue runs", Head: "queue", HeadSHA: "abc", Base: "main", Author: "ada",
			UpdatedAt: updated, URL: "https://git.example.test/pulls/7", State: git.PullRequestOpen, HeadRepository: "Acme/Rules"})
		service := browser(provider)
		Expect(service.PullRequests(ctx, browse.Request{Connection: "rules", Limit: 20})).To(Equal([]browse.PullRequest{
			{Number: 7, Title: "Queue runs", Name: "queue", SHA: "abc", Base: "main", Author: "ada", Date: updated, URL: "https://git.example.test/pulls/7"}}))
		lists, _ := provider.Calls()
		Expect(lists).To(Equal([]git.ListPullRequestsOptions{{Limit: 20}}))

		provider.Set(git.PullRequest{Number: 7, Head: "queue", State: git.PullRequestOpen, HeadRepository: "bea/rules"})
		Expect(service.PullRequests(ctx, browse.Request{Connection: "rules"})).To(ConsistOf(HaveField("Repository", "bea/rules")))
	})

	It("refuses a provider without pull requests", func(ctx SpecContext) {
		_, err := browser(nil).PullRequests(ctx, browse.Request{Connection: "rules"})
		Expect(err).To(MatchError(git.ErrPullRequestsUnsupported))
	})
})
