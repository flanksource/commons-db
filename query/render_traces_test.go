package query_test

import (
	"encoding/json"

	"github.com/flanksource/clicky/formatters"
	"github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/query"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Trace profile presentation", func() {
	It("preserves raw span fields and typed attributes in the interactive document", func() {
		profile := query.Profile{Name: "Service traces", Render: query.RenderTraces, Columns: []query.ColumnDef{{Name: "operation"}}}
		rows := []query.Row{{"operation": "POST /orders", "trace_id": "trace-a", "span_id": "root", "timestamp": "2026-11-02T10:00:00.000100Z", "duration_ms": 1250.25, "_span_attributes": map[string]any{"cached": false, "db.rows": 3}}}
		output, err := query.RenderClickyPage(profile, rows)
		Expect(err).NotTo(HaveOccurred())
		var document formatters.ClickyDocument
		Expect(json.Unmarshal([]byte(output), &document)).To(Succeed())
		cells := document.Node.Rows[0].Cells
		Expect(cells).To(HaveKey("trace_id"))
		Expect(cells).To(HaveKey("duration_ms"))
		Expect(cells["duration_ms"].FilterValue).To(Equal(1250.25))
		Expect(cells["timestamp"].PlainText()).To(Equal("2026-11-02T10:00:00.000100Z"))
		Expect(cells["_span_attributes"].Language).To(Equal("json"))
		Expect(cells["_span_attributes"].Source).To(MatchJSON(`{"cached":false,"db.rows":3}`))
	})

	It("takes a mapped status's filter value from the field the mapping reads", func() {
		profile := query.Profile{
			Name: "Spans", Render: query.RenderTraces, Provider: query.ProviderConfig{Type: "postgres"},
			Spans:   query.SpanMappings{"status": {Source: "span_status"}},
			Columns: []query.ColumnDef{{Name: "status", Type: query.ColumnTypeStatus}},
		}
		row := query.Row{"trace_id": "a", "span_id": "b", "timestamp": "2026-11-02T10:00:00Z", "duration_ms": 1.5, "status": "ok", "span_status": "ERROR"}
		preview, err := query.PreviewMapping(context.New(), profile, []query.Row{row})
		Expect(err).NotTo(HaveOccurred())
		var document formatters.ClickyDocument
		Expect(json.Unmarshal(preview.Document, &document)).To(Succeed())
		cell := document.Node.Rows[0].Cells["status"]
		Expect([]any{cell.PlainText(), cell.FilterValue}).To(Equal([]any{"error", "ERROR"}))
	})

	DescribeTable("filters a normalized status by the value its source compares",
		func(provider string, stored, expected any) {
			profile := query.Profile{
				Name: "Spans", Render: query.RenderTraces, Provider: query.ProviderConfig{Type: provider},
				Columns: []query.ColumnDef{{Name: "status", Type: query.ColumnTypeStatus}},
			}
			row := query.Row{"trace_id": "a", "span_id": "b", "timestamp": "2026-11-02T10:00:00Z", "duration_ms": 1.5, "status": stored}
			preview, err := query.PreviewMapping(context.New(), profile, []query.Row{row})
			Expect(err).NotTo(HaveOccurred())
			Expect(preview.Rows[0]).To(HaveKeyWithValue("status", "ok"))
			var document formatters.ClickyDocument
			Expect(json.Unmarshal(preview.Document, &document)).To(Succeed())
			cell := document.Node.Rows[0].Cells["status"]
			Expect([]any{cell.PlainText(), cell.FilterValue}).To(Equal([]any{"ok", expected}))
		},
		Entry("a SQL column in its own case", "postgres", "OK", "OK"),
		Entry("a SQL column of numeric codes", "sqlite", float64(1), float64(1)),
		Entry("a source that translates the canonical status itself, by the text shown", "opensearch", "OK", nil),
	)
})
