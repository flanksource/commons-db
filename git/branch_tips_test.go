package git_test

import (
	"net/http"
	"time"

	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/commons-db/models"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("An Azure DevOps repository's branch tips", func() {
	It("carry the commit's date, author and first message line", func(ctx SpecContext) {
		api := newFakeAPI(map[string]func(*http.Request) apiReply{
			"GET /acme/Platform/_apis/git/repositories/rules/stats/branches": reply(`{"count":1,"value":[{"name":"feature/a","aheadCount":1,"behindCount":0,
				"commit":{"commitId":"` + headSHA + `","author":{"name":"Ada","date":"2026-12-01T08:00:00Z"},"committer":{"name":"Lin","date":"2026-12-02T09:30:00Z"},"comment":"Fix premium\n\nDetails"}}]}`),
		})
		reader, ok := providerClient(models.ConnectionTypeAzureDevops, api.Server.URL+"/acme", nil).Provider.(git.BranchTipReader)
		Expect(ok).To(BeTrue())
		Expect(reader.BranchTips(ctx, repoURL("https://dev.azure.com/acme/Platform/_git/rules", ""))).To(Equal([]git.BranchTip{
			{Name: "feature/a", SHA: headSHA, Author: "Ada", Subject: "Fix premium", Date: time.Date(2026, 12, 2, 9, 30, 0, 0, time.UTC)}}))
	})
})
