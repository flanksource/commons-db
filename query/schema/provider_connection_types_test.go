package schema_test

import (
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/query/schema"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("ProviderConnectionTypes", func() {
	DescribeTable("names the connection types a provider can run against",
		func(provider string, want []string) {
			got, ok := schema.ProviderConnectionTypes(provider)
			Expect(ok).To(BeTrue())
			Expect(got).To(ConsistOf(want))
		},
		Entry("opensearch also reads elasticsearch", "opensearch", []string{models.ConnectionTypeOpenSearch, models.ConnectionTypeElasticSearch}),
		Entry("opentelemetry reads spans from either search backend", "opentelemetry", []string{
			models.ConnectionTypeOpenTelemetry, models.ConnectionTypeOpenSearch, models.ConnectionTypeElasticSearch,
		}),
		Entry("the generic sql provider accepts any SQL backend", "sql", []string{
			models.ConnectionTypePostgres, models.ConnectionTypeMySQL, models.ConnectionTypeSQLServer,
			models.ConnectionTypeClickHouse, models.ConnectionTypeSQLite,
		}),
		Entry("k8s", "k8s", []string{models.ConnectionTypeKubernetes}),
	)

	It("reports a provider with no connection mapping as unknown", func() {
		_, ok := schema.ProviderConnectionTypes("no-such-provider")
		Expect(ok).To(BeFalse())
	})

	It("returns a copy, so a caller cannot rewrite what the connection picker offers", func() {
		first, _ := schema.ProviderConnectionTypes("postgres")
		first[0] = "tampered"
		again, _ := schema.ProviderConnectionTypes("postgres")
		Expect(again).To(Equal([]string{models.ConnectionTypePostgres}))
	})
})
