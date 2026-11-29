package providers_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/query"
)

// An OpenTelemetry profile reads the same search body as OpenSearch, so it is
// ordered — and therefore pageable — the same way. Without a natural order the
// profile advertises no offset or cursor, and its table has no pager at all.
var _ = Describe("opentelemetry natural order", func() {
	config := func(options map[string]any) query.ProviderConfig {
		options["index"] = "jaeger-span-*"
		return query.ProviderConfig{Type: "opentelemetry", Options: options}
	}

	DescribeTable("derives the order the executed search sorts by",
		func(options map[string]any, expected query.Order) {
			order, err := query.NaturalOrder(config(options))
			Expect(err).ToNot(HaveOccurred())
			Expect(order).To(Equal(expected))
			if expected != nil {
				Expect(order.Pageable()).To(Succeed())
			}
		},
		Entry("keeps the search's own sort and adds the tiebreaker",
			map[string]any{"dateField": "@timestamp", "search": map[string]any{
				"timeField": "startTimeMillis",
				"sort":      []any{map[string]any{"field": "startTimeMillis", "order": "desc"}},
			}},
			query.Order{{Column: "startTimeMillis", Desc: true}, {Column: tiebreaker, Unique: true}}),
		Entry("sorts by the date field, newest first, when the search names no sort",
			map[string]any{"dateField": "@timestamp"},
			query.Order{{Column: "@timestamp", Desc: true}, {Column: tiebreaker, Unique: true}}),
		Entry("names no order when nothing says which field orders the spans",
			map[string]any{},
			nil),
	)

	It("makes a profile with only a provider-level search pageable", func() {
		profile := query.Profile{Name: "otel", Provider: config(map[string]any{
			"dateField": "@timestamp",
			"search": map[string]any{
				"sort": []any{map[string]any{"field": "startTimeMillis", "order": "desc"}},
			},
		})}
		Expect(profile.Pageable()).To(Succeed())
	})
})
