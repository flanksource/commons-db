package providers_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/query"
	_ "github.com/flanksource/commons-db/query/providers"
)

var _ = Describe("exec provider registration", func() {
	It("registers exec with every host but refuses to run it until the host opts in", func() {
		provider, err := query.GetProvider("exec")
		Expect(err).ToNot(HaveOccurred())

		_, err = provider.Execute(context.New(), query.ProviderRequest{
			Options: map[string]any{"command": "printf", "args": []string{`{"name":"dev"}`}},
		})
		Expect(err).To(MatchError(ContainSubstring("query.exec.enabled")))
	})
})
