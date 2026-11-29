package query

import (
	"github.com/flanksource/commons-db/context"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// A column's source names a field of the provider's document. After an unwrap
// rule a document holds keys that themselves contain dots (`process.tags` is
// `{"host.name": ...}`), so the source `process.tags.host.name` can only be read
// by letting a literal key win over splitting at every level.
var _ = DescribeTable("column source paths",
	func(row Row, source string, expected any) {
		profile := Profile{Columns: []ColumnDef{{Name: "host", Source: source}}}
		rows, _, err := applyRowTransforms(context.New(), profile, []Row{row})
		Expect(err).NotTo(HaveOccurred())
		Expect(rows).To(HaveLen(1))
		Expect(rows[0]).To(HaveKeyWithValue("host", expected))
	},
	Entry("a literal top-level key containing dots",
		Row{"process.tags.host.name": "literal"}, "process.tags.host.name", "literal"),
	Entry("nested objects walked by every segment",
		Row{"process": map[string]any{"tags": map[string]any{"host": map[string]any{"name": "nested"}}}},
		"process.tags.host.name", "nested"),
	Entry("a dotted key inside an unwrapped object",
		Row{"process": map[string]any{"tags": map[string]any{"host.name": "unwrapped"}}},
		"process.tags.host.name", "unwrapped"),
	Entry("a dotted key holding the remaining path at the first level",
		Row{"process": map[string]any{"tags.host.name": "tail"}}, "process.tags.host.name", "tail"),
	Entry("the literal key winning over the nested walk",
		Row{
			"process.tags.host.name": "literal",
			"process":                map[string]any{"tags": map[string]any{"host.name": "nested"}},
		}, "process.tags.host.name", "literal"),
	Entry("the literal key winning over splitting at a deeper level",
		Row{"process": map[string]any{
			"tags": map[string]any{"host": map[string]any{"name": "split"}, "host.name": "literal"},
		}}, "process.tags.host.name", "literal"),
)

var _ = It("leaves the column empty when the path stops at a list that was never unwrapped", func() {
	profile := Profile{Columns: []ColumnDef{{Name: "host", Source: "process.tags.host.name"}}}
	row := Row{"process": map[string]any{"tags": []any{map[string]any{"key": "host.name", "value": "x"}}}}
	rows, _, err := applyRowTransforms(context.New(), profile, []Row{row})
	Expect(err).NotTo(HaveOccurred())
	Expect(rows[0]).To(HaveKey("host"))
	Expect(rows[0]["host"]).To(BeNil())
})

var _ = It("keeps the nested document when a column reads a path inside it", func() {
	profile := Profile{Columns: []ColumnDef{{Name: "host", Source: "process.tags.host.name"}, {Name: "pid", Source: "process.tags.process.pid"}}}
	row := Row{"process": map[string]any{"tags": map[string]any{"host.name": "cycle-0", "process.pid": 1}}}
	rows, _, err := applyRowTransforms(context.New(), profile, []Row{row})
	Expect(err).NotTo(HaveOccurred())
	Expect(rows[0]).To(HaveKeyWithValue("host", "cycle-0"))
	Expect(rows[0]).To(HaveKeyWithValue("pid", 1))
	Expect(rows[0]["process"]).To(Equal(map[string]any{"tags": map[string]any{"host.name": "cycle-0", "process.pid": 1}}))
})
