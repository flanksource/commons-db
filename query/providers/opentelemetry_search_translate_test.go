package providers

import (
	"encoding/json"

	"github.com/flanksource/commons-db/otel/span"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/esdsl"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/samber/lo"
)

var _ = Describe("OpenTelemetry search conditions through span row pre-processing", func() {
	jaegerOptions := func(conditions ...esdsl.Condition) OpenTelemetryOptions {
		options := OpenTelemetryOptions{
			Format: "jaeger",
			Unwrap: []span.UnwrapRule{{Field: "tags", As: span.UnwrapKeyValues}, {Field: "payload", As: span.UnwrapJSON}},
			Search: &esdsl.Search{Query: &esdsl.Condition{Op: esdsl.OpBool, Conditions: conditions}},
		}
		options.withDefaults()
		return options
	}
	param := func(op esdsl.Operator, field, name string) esdsl.Condition {
		return esdsl.Condition{Op: op, Field: field, Value: esdsl.Param(name), Optional: true}
	}
	compiledQuery := func(req query.ProviderRequest, options OpenTelemetryOptions) string {
		request, err := buildOpenTelemetryRequest(req, options, openSearchPage{}, openSearchMappings{})
		Expect(err).ToNot(HaveOccurred())
		encoded, err := json.Marshal(request.body["query"])
		Expect(err).ToNot(HaveOccurred())
		return string(encoded)
	}
	declared := map[string]any{"format": "jaeger"}

	It("compiles each condition against the field the span was read from, and prunes an unset param with its entry", func() {
		options := jaegerOptions(
			param(esdsl.OpTerms, "attributes.policy.number", "policy"),
			param(esdsl.OpTerms, "namespace", "namespace"),
			param(esdsl.OpTerms, "service", "service"),
		)
		Expect(compiledQuery(query.ProviderRequest{
			Options: declared, Params: map[string]any{"policy": "P-1", "service": "oipa"},
		}, options)).To(MatchJSON(`{"bool":{"filter":[
			{"nested":{"path":"tags","query":{"bool":{"filter":[{"term":{"tags.key":"policy.number"}},{"terms":{"tags.value":["P-1"]}}]}}}},
			{"terms":{"process.serviceName":["oipa"]}}
		]}}`))
	})

	It("refuses a condition on a path inside JSON-decoded text, naming the field", func() {
		_, err := buildOpenTelemetryRequest(query.ProviderRequest{
			Options: declared, Params: map[string]any{"user": "ann"},
		}, jaegerOptions(param(esdsl.OpTerms, "payload.user", "user")), openSearchPage{}, openSearchMappings{})
		Expect(err).To(MatchError(ContainSubstring(`search condition on "payload.user"`)))
	})

	It("drops the structural include of a list param bound to a tag, and keeps its exclusion on the same entry", func() {
		profile := query.Profile{
			Provider: query.ProviderConfig{Type: "opentelemetry", Options: map[string]any{"format": "jaeger"}},
			Params:   []query.ParamDef{{Name: "policy", Type: query.ParamTypeList, Field: "attributes.policy.number"}},
		}
		bindings, err := profile.ParamFilterBindings()
		Expect(err).ToNot(HaveOccurred())
		Expect(bindings).To(Equal([]query.ColumnFilterBinding{{
			Key: "policy", Label: "policy", Field: "tags.value", Nested: "tags",
			Where: map[string]string{"tags.key": "policy.number"},
			Kind:  query.ColumnFilterKindTerms, Lookup: true, Multi: true,
		}}))

		filter, err := bindings[0].ParseSelection("P-1,!P-2")
		Expect(err).ToNot(HaveOccurred())
		filter.Key, filter.Field, filter.Nested, filter.Where = "policy", bindings[0].Field, bindings[0].Nested, bindings[0].Where
		Expect(compiledQuery(query.ProviderRequest{
			Options: declared, Params: map[string]any{"policy": []any{"P-1"}}, Filters: []query.ColumnFilterValue{filter},
		}, jaegerOptions(param(esdsl.OpTerms, "attributes.policy.number", "policy")))).To(MatchJSON(`{"bool":{
			"filter":[{"bool":{"filter":[{"nested":{"path":"tags","query":{"bool":{"filter":[{"term":{"tags.key":"policy.number"}},{"terms":{"tags.value":["P-1"]}}]}}}}]}}],
			"must_not":[{"nested":{"path":"tags","query":{"bool":{"filter":[{"term":{"tags.key":"policy.number"}},{"terms":{"tags.value":["P-2"]}}]}}}}]
		}}`))
	})

	Describe("a span format the profile does not declare", func() {
		It("offers no filter on a name whose field depends on the format", func() {
			_, err := query.Profile{
				Provider: query.ProviderConfig{Type: "opentelemetry"},
				Columns: []query.ColumnDef{{
					Name: "service", Type: query.ColumnTypeString, Filter: &query.ColumnFilterDef{Lookup: lo.ToPtr(true)},
				}},
			}.ColumnFilterBindings()
			Expect(err).To(MatchError(ContainSubstring("provider.options.format")))
		})

		It("refuses a filter resolved without a format when the connection supplies one that reads it elsewhere", func() {
			options := OpenTelemetryOptions{Format: "jaeger"}
			options.withDefaults()
			_, err := buildOpenTelemetryRequest(query.ProviderRequest{
				Filters: []query.ColumnFilterValue{{Key: "filter.db.name", Field: "db.name", Include: []string{"oipa"}}},
			}, options, openSearchPage{}, openSearchMappings{})
			Expect(err).To(MatchError(SatisfyAll(ContainSubstring(`"db.name"`), ContainSubstring("provider.options.format: jaeger"))))
		})
	})
})
