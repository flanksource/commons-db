package jira_test

import (
	"context"
	"io"
	"net/http"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/jira"
	"github.com/flanksource/commons-db/models"
)

var _ = Describe("Probe", func() {
	DescribeTable("requires an account ID and accepts an account with no email", func(body, account string) {
		server, _ := serve(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, body)
		})
		ctx := context.Background()
		identity, err := jira.Probe(ctx, dbcontext.NewContext(ctx), models.Connection{
			Type: models.ConnectionTypeJira, URL: server.URL, Username: email, Password: apiToken,
		})
		if account == "" {
			Expect(err).To(MatchError(ContainSubstring("no account ID")))
			return
		}
		Expect(err).ToNot(HaveOccurred())
		Expect(identity).To(Equal(jira.Identity{AccountID: account, Site: server.URL}))
	},
		Entry("a null document", `null`, ""),
		Entry("an empty document", `{}`, ""),
		Entry("a blank account ID", `{"accountId":" "}`, ""),
		Entry("an account ID with no email", `{"accountId":"acct-1"}`, accountID),
	)
})
