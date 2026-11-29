package providers

import (
	"github.com/flanksource/commons-db/query"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/samber/lo"
)

var _ = Describe("OpenSearch filter targets through log line mapping", func() {
	translate := func(field string) query.TranslatedFilterTarget {
		translated, err := opensearchProvider{}.TranslateFilterTarget(
			query.ProviderConfig{Type: "opensearch", Options: map[string]any{"index": "logs-*"}},
			query.JSONPathFilterTarget{Field: field},
		)
		Expect(err).ToNot(HaveOccurred())
		return translated
	}
	field := func(name string) query.TranslatedFilterTarget {
		return query.TranslatedFilterTarget{Target: query.JSONPathFilterTarget{Field: name}}
	}

	DescribeTable("maps a log row key to the document field it was read from",
		func(row string, expected query.TranslatedFilterTarget) {
			Expect(translate(row)).To(Equal(expected))
		},
		Entry("the message, read from the field of the same name", "message", field("message")),
		Entry("the timestamp, read from @timestamp", "timestamp", field("@timestamp")),
		Entry("the line id, which is the hit's own id", "id", field("_id")),
		Entry("a label flattened from a nested document field", "kubernetes.pod.name", field("kubernetes.pod.name")),
	)

	DescribeTable("offers no filter on a row key no single document field holds",
		func(row, reason string) {
			Expect(translate(row).Unfilterable).To(ContainSubstring(reason))
		},
		Entry("a count the mapping computes", "count", "computed"),
		Entry("a severity read from log, falling back to a severity label", "severity", `"log"`),
		Entry("a key inside @json text decoded after the read", "payload@json.user", "decoded"),
	)

	It("refuses an explicit filter on a key inside decoded JSON text", func() {
		_, err := query.Profile{
			Provider: query.ProviderConfig{Type: "opensearch", Options: map[string]any{"index": "logs-*"}},
			Columns: []query.ColumnDef{{
				Name: "user", Source: "payload@json.user", Type: query.ColumnTypeString,
				Filter: &query.ColumnFilterDef{Lookup: lo.ToPtr(true)},
			}},
		}.ColumnFilterBindings()
		Expect(err).To(MatchError(ContainSubstring(`column "user" cannot be filtered`)))
	})
})
