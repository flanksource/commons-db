package query_test

import (
	"time"

	"github.com/flanksource/clicky/api"
	"github.com/flanksource/commons-db/query"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Excel export values", func() {
	columns := []api.ColumnDef{
		{Name: "at", Label: "At", Format: api.FormatDate},
		{Name: "wait", Label: "Wait", Format: api.FieldTypeDuration, Unit: "ms"},
		{Name: "note", Label: "Note"},
	}
	instant := time.Date(2026, 12, 22, 18, 26, 27, 689_000_000, time.UTC)

	It("heads a time with its zone and a duration with its unit", func() {
		var labels []string
		for _, column := range query.ExcelColumns(columns) {
			labels = append(labels, column.Label)
		}
		Expect(labels).To(Equal([]string{"At (UTC)", "Wait (ms)", "Note"}))
	})

	DescribeTable("makes a time a UTC date however its source returned it", func(value, expected any) {
		Expect(query.ExcelRow(columns, query.Row{"at": value})).To(Equal(query.Row{"at": expected}))
	},
		Entry("a time in another zone", instant.In(time.FixedZone("CET", 3600)), instant),
		Entry("a pointer to one", &instant, instant),
		Entry("text with an offset", "2026-12-22T20:26:27.689+02:00", instant),
		Entry("text with no zone", "2026-12-22 18:26:27.689", instant),
		Entry("a bare day", "2026-12-22", time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)),
		Entry("no time at all", time.Time{}, nil),
		Entry("text that is no time", "yesterday", "yesterday"),
	)

	It("keeps a duration a number and leaves text columns alone", func() {
		row := query.Row{"wait": 1500 * time.Millisecond, "note": "2026-12-22"}
		Expect(query.ExcelRow(columns, row)).To(Equal(query.Row{"wait": 1500.0, "note": "2026-12-22"}))
	})
})
