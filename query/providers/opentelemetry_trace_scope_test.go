package providers

import (
	"encoding/json"

	"github.com/flanksource/clicky/formatters"
	"github.com/flanksource/commons-db/query"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/samber/lo"
)

var _ = Describe("Trace scope on an OpenTelemetry profile shown as a table", func() {
	const traceID = "2963f555bcc337250b75f16f9e9261dd"

	traceColumn := query.ColumnDef{
		Name: "traceID", Type: query.ColumnTypeString, Hidden: true,
		Filter: &query.ColumnFilterDef{Disabled: true},
	}
	operation := query.ColumnDef{Name: "operationName", Type: query.ColumnTypeString}
	profile := func(options map[string]any, columns ...query.ColumnDef) query.Profile {
		return query.Profile{
			Name:     "otel",
			Provider: query.ProviderConfig{Type: "opentelemetry", Options: options},
			Columns:  columns,
		}
	}
	jaeger := map[string]any{"format": "jaeger"}

	It("scopes a request to one trace through the field Jaeger keeps the trace id in", func() {
		filters, err := query.ResolveColumnFilters(profile(jaeger, operation, traceColumn), map[string]any{query.TraceScopeKey: traceID})
		Expect(err).ToNot(HaveOccurred())
		Expect(filters).To(ConsistOf(And(HaveField("Field", "traceID"), HaveField("Include", []string{traceID}))))
	})

	It("names the declared column that holds the trace id, so the table can link it", func() {
		column, err := profile(jaeger, operation, traceColumn).TraceIDColumn()
		Expect(err).ToNot(HaveOccurred())
		Expect(column).To(Equal("traceID"))
	})

	It("follows the configured trace id field on a flat index, and a column renamed from it", func() {
		renamed := query.ColumnDef{Name: "trace", Source: "trace_id", Type: query.ColumnTypeString}
		column, err := profile(map[string]any{"format": "flat", "traceIdField": "trace_id"}, operation, renamed).TraceIDColumn()
		Expect(err).ToNot(HaveOccurred())
		Expect(column).To(Equal("trace"))
	})

	It("names no column when the profile does not declare the one holding the trace id", func() {
		column, err := profile(jaeger, operation).TraceIDColumn()
		Expect(err).ToNot(HaveOccurred())
		Expect(column).To(BeEmpty())
	})

	columnsOf := func(p query.Profile) []formatters.ClickyColumn {
		output, err := query.RenderClickyPage(p, []query.Row{{"operationName": "GET /health", "traceID": traceID}})
		Expect(err).ToNot(HaveOccurred())
		var document formatters.ClickyDocument
		Expect(json.Unmarshal([]byte(output), &document)).To(Succeed())
		return document.Node.Columns
	}

	It("lists the trace id column, hidden until shown, marked as the trace id in the interactive document", func() {
		marked := lo.Map(columnsOf(profile(jaeger, operation, traceColumn)), func(column formatters.ClickyColumn, _ int) [3]any {
			return [3]any{column.Name, column.Kind, column.DefaultHidden}
		})
		Expect(marked).To(Equal([][3]any{
			{"operationName", "", false},
			{"traceID", string(query.ColumnKindTraceID), true},
		}))
	})

	It("leaves a traces render alone, which is already the trace view", func() {
		traces := profile(jaeger, operation, traceColumn)
		traces.Render = query.RenderTraces
		Expect(lo.Map(columnsOf(traces), func(column formatters.ClickyColumn, _ int) string { return column.Kind })).
			ToNot(ContainElement(string(query.ColumnKindTraceID)))
	})

	It("adds the span document only to a profile asked to serve one trace", func() {
		rows := []query.Row{{"operationName": "GET /health", "traceID": traceID, "_trace": map[string]any{"traceId": traceID}}}
		render := func(p query.Profile) map[string]formatters.ClickyNode {
			output, err := query.RenderClickyPage(p, rows)
			Expect(err).ToNot(HaveOccurred())
			var document formatters.ClickyDocument
			Expect(json.Unmarshal([]byte(output), &document)).To(Succeed())
			return document.Node.Rows[0].Cells
		}
		listing := profile(jaeger, operation, traceColumn)
		Expect(render(listing)).ToNot(HaveKey("_trace"))
		Expect(render(listing.WithTraceDocument())).To(HaveKey("_trace"))
		Expect(render(listing.WithTraceDocument())["_trace"].Language).To(Equal("json"))
	})
})
