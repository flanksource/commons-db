package providers

import (
	"fmt"

	opensearchinspect "github.com/flanksource/commons-db/inspect/opensearch"
	"github.com/flanksource/commons-db/otel/span"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/providers/internal/providerkit"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("column filter statistics", func() {
	It("caps OpenSearch metadata probes to backend-safe field batches", func() {
		fields := make([]string, 126)
		for index := range fields {
			fields[index] = fmt.Sprintf("field_%d", index)
		}
		batches := providerkit.FieldBatches(fields, openSearchColumnStatsBatchSize)
		Expect(batches).To(HaveLen(3))
		for _, batch := range batches {
			Expect(len(batch)).To(BeNumerically("<=", openSearchColumnStatsBatchSize))
		}
	})

	It("probes the field each OpenTelemetry column's filter translates to, and suggests the rest off", func() {
		options := OpenTelemetryOptions{Format: "jaeger", Unwrap: []span.UnwrapRule{{Field: "tags", As: span.UnwrapKeyValues}}}
		options.withDefaults()
		inspected, translated, disabled := openTelemetryInspectionColumns([]query.ColumnDef{
			{Name: "service"},
			{Name: "scope", Source: "tags.otel.scope.name"},
			{Name: "status"},
			{Name: "flags"},
		}, options)
		Expect(inspected).To(Equal([]query.ColumnDef{
			{Name: "service", Source: "process.serviceName"},
			{Name: "scope", Source: "tags.value"},
			{Name: "flags", Source: "flags"},
		}))
		Expect(disabled).To(Equal([]string{"status"}))

		// The mapping marks tags.value nested, so the probe suggests it with its
		// field and container; the translation already supplies both, and a
		// suggestion that declared them would lose the entry the tag is pinned to.
		result := translatedInspectionResult(query.ColumnInspectionResult{Filters: map[string]*query.ColumnFilterDef{
			"scope": {Kind: query.ColumnFilterKindExact, Field: "tags.value", Nested: "tags"},
		}}, translated, disabled)
		Expect(result.Filters).To(Equal(map[string]*query.ColumnFilterDef{
			"scope":  {Kind: query.ColumnFilterKindExact},
			"status": {Disabled: true},
		}))
	})

	It("uses OpenSearch mappings and distinct counts instead of sampled rows", func() {
		columns := []query.ColumnDef{
			{Name: "service", Type: query.ColumnTypeString},
			{Name: "message", Type: query.ColumnTypeString},
			{Name: "trace_id", Type: query.ColumnTypeString},
			{Name: "mixed", Type: query.ColumnTypeString},
		}
		fields := []opensearchinspect.Field{
			{Name: "service", Types: []string{"text"}, Searchable: true},
			{Name: "service.keyword", Types: []string{"keyword"}, Searchable: true, Aggregatable: true},
			{Name: "message", Types: []string{"text"}, Searchable: true},
			{Name: "message.keyword", Types: []string{"keyword"}, Searchable: true, Aggregatable: true},
			{Name: "trace_id", Types: []string{"keyword"}, Searchable: true, Aggregatable: true},
			{Name: "mixed", Types: []string{"keyword", "text"}, Conflicting: true},
		}

		Expect(openSearchFilterSuggestions(columns, fields, map[string]int64{
			"service.keyword": 12,
			"message.keyword": 51,
			"trace_id":        51,
		})).To(Equal(map[string]*query.ColumnFilterDef{
			"service":  {Kind: query.ColumnFilterKindTerms, Field: "service.keyword"},
			"message":  {Kind: query.ColumnFilterKindText},
			"trace_id": {Kind: query.ColumnFilterKindExact},
			"mixed":    {Disabled: true},
		}))
	})

	It("treats a truncated OpenSearch terms probe as high cardinality", func() {
		counts, err := parseOpenSearchColumnStats(map[string]any{
			"__cdb_column_0": map[string]any{
				"buckets":             []any{map[string]any{"key": "one"}},
				"sum_other_doc_count": float64(7),
			},
		}, []string{"service"})
		Expect(err).ToNot(HaveOccurred())
		Expect(counts).To(Equal(map[string]int64{
			"service": query.DefaultFilterLookupLimit + 1,
		}))
	})
})
