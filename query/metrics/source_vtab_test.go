package metrics

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/plugin/datasource"
)

var _ = Describe("data source tables", func() {
	var reads []map[string]any
	configs := datasource.Table{
		Name: "configs",
		Columns: []datasource.Column{
			{Name: "id", Type: datasource.TypeInteger}, {Name: "name", Type: datasource.TypeText},
			{Name: "live", Type: datasource.TypeBoolean}, {Name: "tags", Type: datasource.TypeJSON},
		},
		Arguments: []datasource.Argument{
			{Name: "search", Type: datasource.TypeText, Required: true}, {Name: "max", Type: datasource.TypeInteger},
		},
	}
	source := &SourceTables{Tables: []datasource.Table{configs}, Read: func(table string, arguments map[string]any) ([]map[string]any, error) {
		if arguments["search"] == "boom" {
			return nil, errBoom
		}
		reads = append(reads, arguments)
		if arguments["search"] == "none" {
			return nil, nil
		}
		return []map[string]any{
			{"id": int64(1), "name": "api", "live": true, "tags": map[string]any{"env": "prod"}},
			{"id": int64(2), "name": "web", "live": false, "tags": nil},
		}, nil
	}}
	run := func(statement string, args ...any) ([]map[string]any, error) {
		return Execute(context.Background(), Request{SQL: statement, Args: args, Source: source, Profiles: func(name string) (ProfileTable, error) {
			if name == "empty" {
				return ProfileTable{Columns: []string{"q"}}, nil
			}
			return ProfileTable{Columns: []string{"q", "name"}, Rows: []map[string]any{{"q": "a", "name": "api"}, {"q": "a", "name": "web"}, {"q": "b", "name": "api"}}}, nil
		}}, nil)
	}
	BeforeEach(func() { reads = nil })

	It("uses a CTE that shadows a datasource without binding its arguments", func() {
		statement := `WITH Configs AS (SELECT q AS search FROM profiles.wanted)
			SELECT DISTINCT search FROM configs WHERE search IN ('a', 'b') ORDER BY search`
		plan, err := planSQL(statement, source.names(), source)
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.SourceTables).To(BeEmpty())
		rows, err := run(statement)
		Expect(err).NotTo(HaveOccurred())
		Expect(rows).To(Equal([]map[string]any{{"search": "a"}, {"search": "b"}}))
		Expect(reads).To(BeEmpty())
	})

	It("reads an outer datasource even when a nested query defines a CTE with its name", func() {
		rows, err := run(`SELECT id FROM configs WHERE search = 'x'
			AND EXISTS (WITH configs AS (SELECT 1 AS n) SELECT n FROM configs) ORDER BY id`)
		Expect(err).NotTo(HaveOccurred())
		Expect(rows).To(Equal([]map[string]any{{"id": int64(1)}, {"id": int64(2)}}))
		Expect(reads).To(Equal([]map[string]any{{"search": "x"}}))
	})

	It("resolves an enclosing CTE inside a subquery", func() {
		rows, err := run(`WITH configs AS (SELECT q AS search FROM profiles.wanted)
			SELECT 1 AS n WHERE EXISTS (SELECT 1 FROM configs WHERE search IN ('a'))`)
		Expect(err).NotTo(HaveOccurred())
		Expect(rows).To(Equal([]map[string]any{{"n": int64(1)}}))
		Expect(reads).To(BeEmpty())
	})

	It("reads the rows an argument selects, with nested values as JSON text", func() {
		rows, err := run(`SELECT * FROM configs WHERE search = 'x' AND max = '5' ORDER BY id`)
		Expect(err).NotTo(HaveOccurred())
		Expect(rows).To(Equal([]map[string]any{
			{"id": int64(1), "name": "api", "live": int64(1), "tags": `{"env":"prod"}`},
			{"id": int64(2), "name": "web", "live": int64(0), "tags": nil},
		}))
		Expect(reads).To(Equal([]map[string]any{{"search": "x", "max": int64(5)}}))
	})

	It("takes arguments as a call, and bound parameters", func() {
		rows, err := run(`SELECT count(*) AS n FROM configs(__cdb_query_param_0__)`, "bound")
		Expect(err).NotTo(HaveOccurred())
		Expect(rows).To(Equal([]map[string]any{{"n": int64(2)}}))
		Expect(reads).To(Equal([]map[string]any{{"search": "bound"}}))
	})

	It("takes an argument from a joined profile, reading each value once", func() {
		rows, err := run(`SELECT p.q, c.id FROM configs c JOIN profiles.wanted p ON c.search = p.q AND c.name = p.name ORDER BY p.q, c.id`)
		Expect(err).NotTo(HaveOccurred())
		Expect(rows).To(Equal([]map[string]any{{"q": "a", "id": int64(1)}, {"q": "a", "id": int64(2)}, {"q": "b", "id": int64(1)}}))
		Expect(reads).To(ConsistOf(map[string]any{"search": "a"}, map[string]any{"search": "b"}))
	})

	DescribeTable("refuses", func(statement, message string) {
		_, err := run(statement)
		Expect(err).To(MatchError(ContainSubstring(message)))
		Expect(reads).To(Or(BeEmpty(), HaveLen(1)))
	},
		Entry("a missing required argument", `SELECT * FROM configs`, `requires the argument "search"`),
		Entry("a missing binding after an empty join", `SELECT * FROM profiles.empty p CROSS JOIN configs c`, `requires the argument "search"`),
		Entry("a singleton IN without rows", `SELECT * FROM configs c WHERE c.search IN ('none')`, `"search" is an argument`),
		Entry("IN on an outer datasource with a nested CTE", `SELECT id FROM configs WHERE search IN ('none')
			AND EXISTS (WITH configs AS (SELECT q FROM profiles.wanted) SELECT q FROM configs)`, `"search" is an argument`),
		Entry("an extra inequality without rows", `SELECT * FROM configs WHERE search = 'none' AND search > 'a'`, `"search" is an argument`),
		Entry("an argument matched by LIKE", `SELECT * FROM configs WHERE search = 'x' AND max LIKE '5%'`, `"max" is an argument`),
		Entry("an argument inside OR", `SELECT * FROM configs WHERE search = 'x' AND (max = 5 OR name = 'api')`, `"max" is an argument`),
		Entry("an argument matched by >, though no row is read", `SELECT count(*) AS n FROM configs WHERE search = 'none' AND max > 0`, `"max" is an argument`),
		Entry("a NULL argument", `SELECT * FROM configs WHERE search = NULL`, `"search" is NULL`),
		Entry("a value of another type", `SELECT * FROM configs WHERE search = 'x' AND max = 'many'`, `argument max is not integer`),
		Entry("a table the source does not have", `SELECT * FROM insights`, `no table insights (it has: configs)`),
		Entry("a failed read", `SELECT * FROM configs WHERE search = 'boom'`, errBoom.Error()),
	)
})
