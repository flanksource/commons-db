package query

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = DescribeTable("ColumnDef.clickyFormat",
	func(col ColumnDef, expected string) {
		Expect(col.clickyFormat()).To(Equal(expected))
	},
	Entry("datetime -> date", ColumnDef{Type: ColumnTypeDateTime}, "date"),
	// An age is an instant shown relative to now; the value is still a date.
	Entry("age -> date", ColumnDef{Type: ColumnTypeAge}, "date"),
	Entry("duration -> duration", ColumnDef{Type: ColumnTypeDuration}, "duration"),
	Entry("bytes -> bytes", ColumnDef{Type: ColumnTypeBytes}, "bytes"),
	Entry("number -> float", ColumnDef{Type: ColumnTypeNumber}, "float"),
	Entry("string -> empty", ColumnDef{Type: ColumnTypeString}, ""),
	Entry("explicit Format overrides Type", ColumnDef{Type: ColumnTypeNumber, Format: "currency"}, "currency"),
)

// Every type whose values are instants, which is what record stores parse and
// time columns require; datetime and age differ only in how they display.
var _ = DescribeTable("ColumnType.IsTime",
	func(columnType ColumnType, expected bool) {
		Expect(columnType.IsTime()).To(Equal(expected))
	},
	Entry("datetime", ColumnTypeDateTime, true),
	Entry("age", ColumnTypeAge, true),
	Entry("duration is elapsed time, not an instant", ColumnTypeDuration, false),
	Entry("string", ColumnTypeString, false),
)

var _ = It("offers age as a declarable column type", func() {
	Expect(ColumnTypeValues()).To(ContainElement("age"))
})
