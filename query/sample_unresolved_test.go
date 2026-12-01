package query

import (
	"github.com/flanksource/commons-db/context"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Unresolved sample columns", func() {
	spanRow := func() Row {
		return Row{"duration": 3000, "_trace": map[string]any{
			"traceId": "t1", "spanId": "s1", "startedAt": "2026-11-30T07:00:00Z",
			"durationMs": 3, "service": "api", "operation": "GET", "status": "ok",
		}}
	}

	It("names the declared span columns no sampled row has a value for, without failing the preview", func() {
		profile := Profile{Render: RenderTraces, Columns: []ColumnDef{
			{Name: "canonical", Source: "duration_ms"},
			{Name: "raw", Source: "duration"},
			{Name: "missing", Source: "no_such_field"},
			{Name: "unmatched", Source: "_span_attributes", JSONPath: `$["http.method"]`},
		}}
		result, err := PreviewMapping(context.New(), profile, []Row{spanRow()})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.UnresolvedColumns).To(Equal([]UnresolvedColumn{
			{Name: "missing", Reason: UnresolvedNoValue},
			{Name: "unmatched", Reason: UnresolvedNoValue},
		}))
	})

	It("says a column that declares nothing to read has no source, rather than that the data lacks it", func() {
		added := "column_7"
		profile := Profile{Columns: []ColumnDef{{Name: "id"}, {Name: added, Type: ColumnTypeString}}}
		result, err := PreviewMapping(context.New(), profile, []Row{{"id": 1}})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.UnresolvedColumns).To(Equal([]UnresolvedColumn{{Name: added, Reason: UnresolvedNoSource}}))
	})

	It("reports an expression that is null in every row as reading nothing, not as lacking a source", func() {
		profile := Profile{Columns: []ColumnDef{{Name: "owner", CEL: "has(row.owner) ? row.owner : null"}}}
		result, err := PreviewMapping(context.New(), profile, []Row{{"id": 1}})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.UnresolvedColumns).To(Equal([]UnresolvedColumn{{Name: "owner", Reason: UnresolvedNoValue}}))
	})

	It("treats a column an alias produces as having a source", func() {
		profile := Profile{
			Aliases: []AliasDef{{Name: "owner", CEL: "has(row.owner) ? row.owner : null"}},
			Columns: []ColumnDef{{Name: "owner"}},
		}
		result, err := PreviewMapping(context.New(), profile, []Row{{"id": 1}})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.UnresolvedColumns).To(Equal([]UnresolvedColumn{{Name: "owner", Reason: UnresolvedNoValue}}))
	})

	It("counts a column resolved when any sampled row has it, so a sparse field is not reported", func() {
		profile := Profile{Columns: []ColumnDef{{Name: "region", Source: "zone"}}}
		result, err := PreviewMapping(context.New(), profile, []Row{{"id": 1}, {"id": 2, "zone": "eu-west"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.UnresolvedColumns).To(BeEmpty())
	})

	It("reports nothing for an empty sample, which says nothing about the columns", func() {
		profile := Profile{Columns: []ColumnDef{{Name: "region", Source: "zone"}}}
		result, err := PreviewMapping(context.New(), profile, []Row{})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.UnresolvedColumns).To(BeEmpty())
	})

	It("names the unresolved columns of a provider sample", func() {
		original := providerRegistry["postgres"]
		providerRegistry["postgres"] = sampleTestProvider{rows: []Row{{"id": 1, "name": "alpha"}}}
		DeferCleanup(func() { providerRegistry["postgres"] = original })
		result, err := Sample(context.New(), Profile{
			Name: "sample", Provider: ProviderConfig{Type: "postgres"}, Query: "SELECT id, name FROM jobs",
			Columns: []ColumnDef{{Name: "id"}, {Name: "title", Source: "name"}, {Name: "owner"}},
		}, SampleOptions{Page: PageRequest{Limit: 10}})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.UnresolvedColumns).To(Equal([]UnresolvedColumn{{Name: "owner", Reason: UnresolvedNoSource}}))
	})
})
