package providers

import (
	"encoding/json"

	"github.com/flanksource/commons-db/logs/opensearch"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/esdsl"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/samber/lo"
)

var _ = Describe("OpenTelemetry filter targets through span row pre-processing", func() {
	jaeger := map[string]any{
		"format": "jaeger",
		"unwrap": []any{
			map[string]any{"field": "process.tags", "as": "key_values"},
			map[string]any{"field": "tags", "as": "key_values"},
			map[string]any{"field": "payload", "as": "json"},
		},
	}
	tagEntry := func(container, key string) query.TranslatedFilterTarget {
		return query.TranslatedFilterTarget{
			Target: query.JSONPathFilterTarget{
				Field: container + ".value", Container: container,
				Where: map[string]string{container + ".key": key},
			},
			Nested: container,
		}
	}
	translate := func(options map[string]any, field string) query.TranslatedFilterTarget {
		translated, err := openTelemetryProvider{}.TranslateFilterTarget(
			query.ProviderConfig{Type: "opentelemetry", Options: options},
			query.JSONPathFilterTarget{Field: field},
		)
		Expect(err).ToNot(HaveOccurred())
		return translated
	}

	DescribeTable("maps a span row path back to the document selection it was read from",
		func(options map[string]any, field string, expected query.TranslatedFilterTarget) {
			Expect(translate(options, field)).To(Equal(expected))
		},
		Entry("a key/value-unwrapped tag whose key is dotted", jaeger, "tags.otel.scope.name", tagEntry("tags", "otel.scope.name")),
		Entry("the longest unwrap rule naming the path", jaeger, "process.tags.host.name", tagEntry("process.tags", "host.name")),
		Entry("a document field no pre-processing touches", map[string]any{}, "flags",
			query.TranslatedFilterTarget{Target: query.JSONPathFilterTarget{Field: "flags"}}),
		Entry("a canonical span name on a Jaeger index", jaeger, "service",
			query.TranslatedFilterTarget{Target: query.JSONPathFilterTarget{Field: "process.serviceName"}}),
		Entry("a normalized span attribute on a Jaeger index", jaeger, "_span_attributes.db.operation", tagEntry("tags", "db.operation")),
		Entry("an attribute promoted to the top of a Jaeger row", jaeger, "db.name", tagEntry("tags", "db.name")),
	)

	It("reports a path inside JSON-decoded text as not filterable", func() {
		Expect(translate(jaeger, "payload.user").Unfilterable).To(ContainSubstring(`unwrapped from JSON text in "payload"`))
	})

	Describe("a profile column reading an unwrapped tag", func() {
		profile := func(columns ...query.ColumnDef) query.Profile {
			return query.Profile{
				Provider: query.ProviderConfig{Type: "opentelemetry", Options: jaeger},
				Columns:  columns,
			}
		}
		scope := query.ColumnDef{Name: "scope", Source: "tags.otel.scope.name", Type: query.ColumnTypeString}

		It("binds the filter and its value lookup to the tag's own entry", func() {
			bindings, err := profile(scope).ColumnFilterBindings()
			Expect(err).ToNot(HaveOccurred())
			Expect(bindings).To(Equal([]query.ColumnFilterBinding{{
				Column: "scope", Key: "filter.scope", Label: "scope",
				Field: "tags.value", Nested: "tags", Where: map[string]string{"tags.key": "otel.scope.name"},
				Kind: query.ColumnFilterKindTerms, Lookup: true, Multi: true,
			}}))
		})

		It("compiles filter.scope into a nested key/value query", func() {
			filters, err := query.ResolveColumnFilters(profile(scope), map[string]any{"filter.scope": "com.acme.telemetry"})
			Expect(err).ToNot(HaveOccurred())
			options := OpenTelemetryOptions{}
			options.withDefaults()
			request, err := buildOpenTelemetryRequest(query.ProviderRequest{Filters: filters}, options, openSearchPage{}, openSearchMappings{})
			Expect(err).ToNot(HaveOccurred())

			compiled := request.body["query"].(map[string]any)["bool"].(map[string]any)
			Expect(compiled["filter"]).To(ContainElement(esdsl.NestedClause("tags", []any{
				esdsl.TermClause("tags.key", "otel.scope.name"),
				map[string]any{"terms": map[string]any{"tags.value": []any{"com.acme.telemetry"}}},
			})))
		})

		It("sorts by the tag's own entry with a nested sort", func() {
			sorted := profile(scope, query.ColumnDef{Name: "span", Source: "spanID", Type: query.ColumnTypeString})
			sorted.Order = query.Order{{Column: "spanID", Unique: true}}
			order, err := sorted.RequestedOrder("scope", true)
			Expect(err).ToNot(HaveOccurred())
			Expect(order).To(Equal(query.Order{
				{Column: "tags.value", Desc: true, Nested: "tags", Where: map[string]string{"tags.key": "otel.scope.name"}},
				{Column: "spanID", Unique: true},
			}))

			options := OpenTelemetryOptions{Format: "jaeger"}
			options.withDefaults()
			request, err := buildOpenTelemetryRequest(query.ProviderRequest{Options: jaeger, Order: order}, options, openSearchPage{}, openSearchMappings{})
			Expect(err).ToNot(HaveOccurred())
			encoded, err := json.Marshal(request.body["sort"])
			Expect(err).ToNot(HaveOccurred())
			Expect(string(encoded)).To(MatchJSON(`[
				{"tags.value":{"order":"desc","missing":"_last","nested":{"path":"tags","filter":{"term":{"tags.key":"otel.scope.name"}}}}},
				{"spanID":{"order":"asc"}}
			]`))
		})

		It("refuses to cut a cursor after a span that carries no entry for the sorted tag", func() {
			order := query.Order{
				{Column: "tags.value", Nested: "tags", Where: map[string]string{"tags.key": "otel.scope.name"}},
				{Column: "spanID", Unique: true},
			}
			_, err := openSearchSortKeys(opensearch.Response{Hits: opensearch.HitsInfo{Hits: []opensearch.SearchHit{{Sort: []any{nil, "span-1"}}}}}, order)
			Expect(err).To(MatchError(ContainSubstring(`no "otel.scope.name" entry`)))
		})

		It("refuses an explicit filter on a path inside JSON-decoded text", func() {
			_, err := profile(query.ColumnDef{
				Name: "user", Source: "payload.user", Type: query.ColumnTypeString,
				Filter: &query.ColumnFilterDef{Lookup: lo.ToPtr(true)},
			}).ColumnFilterBindings()
			Expect(err).To(MatchError(ContainSubstring(`column "user" cannot be filtered`)))
		})
	})
})
