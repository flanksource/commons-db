package datasources_test

import (
	stdcontext "context"
	"math"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/plugin"
	"github.com/flanksource/commons-db/plugin/datasource"
	"github.com/flanksource/commons-db/plugin/datasource/datasourcetest"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/datasources"
	_ "github.com/flanksource/commons-db/query/providers"
)

func TestDatasources(t *testing.T) {
	datasourcetest.ServeFake()
	RegisterFailHandler(Fail)
	RunSpecs(t, "Data source providers")
}

func register(mode string) {
	GinkgoHelper()
	dir := GinkgoT().TempDir()
	Expect(datasourcetest.Install(dir, "fake", "TestDatasources", mode)).To(Succeed())
	registry := datasource.Open(datasource.Options{Host: "test", Binaries: datasources.Discover(plugin.SearchPath{Dirs: dir})})
	Expect(registry.Types()).To(Equal([]string{"fake"}))
	release, err := datasources.Register(registry)
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(func() {
		release()
		Expect(registry.Close()).To(Succeed())
	})
}

func profile(statement string, options map[string]any) query.Profile {
	return query.Profile{Name: "rows", Query: statement, Provider: query.ProviderConfig{Type: "fake", Options: options}}
}

func names(rows []query.Row) []any {
	all := []any{}
	for _, row := range rows {
		all = append(all, row["name"])
	}
	return all
}

var _ = Describe("a data source provider", func() {
	items := map[string]any{"table": "items"}
	var ctx context.Context
	BeforeEach(func() { ctx = context.NewContext(stdcontext.Background()) })

	It("answers a table's rows with nested values kept, leaving out an empty argument", func() {
		register("good")
		result, err := query.Execute(ctx, profile("", map[string]any{"table": "items", "arguments": map[string]any{"min": "4", "only": ""}}))
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Rows).To(Equal([]query.Row{{"id": int64(1)<<53 + 5, "name": "item-4", "nested": map[string]any{"index": int64(4)}}}))
	})

	It("answers SQL over its tables, joined with a profile", func() {
		register("good")
		joined := query.WithProfileResolver(ctx, query.ProfileResolver{Resolve: func(_ stdcontext.Context, name string) (query.Profile, error) {
			child := profile("", items)
			child.Name = name
			return child, nil
		}})
		result, err := query.Execute(joined, profile("SELECT i.name, json_extract(p.nested, '$.index') AS position FROM items i JOIN profiles.others p ON p.id = i.id WHERE i.min = 3 ORDER BY i.name DESC", nil))
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Rows).To(Equal([]query.Row{{"name": "item-4", "position": int64(4)}, {"name": "item-3", "position": int64(3)}}))
	})

	DescribeTable("pages by cursor and by offset, with no gap", func(p query.Profile) {
		register("good")
		var walked []any
		cursor := query.Cursor("")
		for range 3 {
			for page, err := range query.ExecutePages(ctx, p, query.PageRequest{Limit: 2, Cursor: cursor, Strategy: query.PagingCursor}) {
				Expect(err).NotTo(HaveOccurred())
				walked, cursor = append(walked, names(page.Rows)...), page.Next
				break
			}
		}
		Expect(walked).To(Equal([]any{"item-0", "item-1", "item-2", "item-3", "item-4"}))
		Expect(cursor.IsZero()).To(BeTrue())
		for page, err := range query.ExecutePages(ctx, p, query.PageRequest{Limit: 3, Offset: 1}) {
			Expect(err).NotTo(HaveOccurred())
			Expect(names(page.Rows)).To(Equal([]any{"item-1", "item-2", "item-3"}))
			break
		}
	},
		Entry("of a table", profile("", items)),
		Entry("of SQL", profile("SELECT name FROM items ORDER BY name", nil)),
	)

	DescribeTable("keeps child warnings and truncation separate from metric notices", func(mode string, truncated bool) {
		register(mode)
		joined := query.WithProfileResolver(ctx, query.ProfileResolver{Resolve: func(stdcontext.Context, string) (query.Profile, error) {
			return profile("", items), nil
		}})
		result, err := query.Execute(joined, query.Profile{Name: "parent", Query: "SELECT name FROM profiles.child", Provider: query.ProviderConfig{
			Type: "prometheus", Options: map[string]any{"language": "sql", "url": "http://localhost", "range": map[string]any{"start": "now-1h", "end": "now", "step": "30s"}},
		}})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Rows).NotTo(BeEmpty())
		Expect(result.Warnings).To(Equal([]query.Warning{{Source: "fake", Message: "two items have no name", Count: 2}}))
		Expect(result.Truncated).To(Equal(truncated))
		Expect(result.Metrics).To(BeNil())
	},
		Entry("complete rows with warnings", "warning", false),
		Entry("truncated rows with warnings", "partial", true),
	)

	DescribeTable("resumes after a row that is named without the plugin's cursor", func(p query.Profile) {
		register("good")
		for page, err := range query.ExecutePages(ctx, p, query.PageRequest{Limit: 2, Strategy: query.PagingCursor, After: []any{"2"}}) {
			Expect(err).NotTo(HaveOccurred())
			Expect(names(page.Rows)).To(Equal([]any{"item-2", "item-3"}))
			break
		}
	},
		Entry("of a table", profile("", items)),
		Entry("of SQL", profile("SELECT name FROM items ORDER BY name", nil)),
	)

	DescribeTable("answers every row after an offset when the limit is the largest there is", func(p query.Profile) {
		register("good")
		for page, err := range query.ExecutePages(ctx, p, query.PageRequest{Limit: math.MaxInt, Offset: 1}) {
			Expect(err).NotTo(HaveOccurred())
			Expect(names(page.Rows)).To(Equal([]any{"item-1", "item-2", "item-3", "item-4"}))
			break
		}
	},
		Entry("of a table", profile("", items)),
		Entry("of SQL", profile("SELECT name FROM items ORDER BY name", nil)),
	)

	DescribeTable("refuses to resume before the first row", func(p query.Profile) {
		register("good")
		var problem error
		for _, err := range query.ExecutePages(ctx, p, query.PageRequest{Limit: 2, Strategy: query.PagingCursor, After: []any{"-1"}}) {
			problem = err
			break
		}
		Expect(problem).To(MatchError(ContainSubstring("cursor position -1 is not a row number")))
	},
		Entry("of a table", profile("", items)),
		Entry("of SQL", profile("SELECT name FROM items ORDER BY name", nil)),
	)

	It("gives a table a whole number past 2^53 as it is", func() {
		register("good")
		result, err := query.Execute(ctx, profile("", map[string]any{"table": "items", "arguments": map[string]any{"min": int64(9007199254740997)}}))
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Rows).To(BeEmpty())
	})

	It("binds a parameter's value rather than writing it into SQL, also when the table is empty text", func() {
		register("good")
		registered, err := query.GetProvider("fake")
		Expect(err).NotTo(HaveOccurred())
		binds := registered.(query.QueryParameterizationSelector).ParameterizesQuery
		Expect(binds(query.ProviderConfig{})).To(BeTrue())
		Expect(binds(query.ProviderConfig{Options: map[string]any{"table": ""}})).To(BeTrue())
		Expect(binds(query.ProviderConfig{Options: items})).To(BeFalse())
	})

	It("fills an offset page that no one frame holds", func() {
		register("good")
		for page, err := range query.ExecutePages(ctx, profile("", map[string]any{"table": "big"}), query.PageRequest{Limit: 9, Offset: 2}) {
			Expect(err).NotTo(HaveOccurred())
			Expect(page.Rows).To(HaveLen(9))
			Expect(page.Rows[0]["id"]).To(Equal(int64(2)))
			Expect(page.HasMore).To(BeTrue())
			break
		}
	})

	DescribeTable("says what its rows leave out", func(p query.Profile) {
		register("partial")
		result, err := query.Execute(ctx, p)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Truncated).To(BeTrue())
		Expect(result.Warnings).To(Equal([]query.Warning{{Source: "fake", Message: "two items have no name", Count: 2}}))
	},
		Entry("of a table", profile("", items)),
		Entry("of SQL", profile("SELECT name FROM items", nil)),
	)

	It("reads through a resolved connection", func() {
		register("connected")
		ctx = ctx.WithConnectionResolver(func(context.Context, string) (*models.Connection, error) {
			return &models.Connection{Name: "beta", Type: "fake", URL: "https://example.com"}, nil
		})
		p := profile("", items)
		p.Provider.Connection = "connection://fake/beta"
		Expect(query.Execute(ctx, p)).To(HaveField("Rows", HaveLen(5)))
	})

	DescribeTable("refuses", func(p query.Profile, message string) {
		register("good")
		_, err := query.Execute(ctx, p)
		Expect(err).To(MatchError(ContainSubstring(message)))
	},
		Entry("neither a table nor SQL", profile("", nil), "either options.table or a SQL query"),
		Entry("both", profile("SELECT 1", items), "either options.table or a SQL query"),
		Entry("an option it does not have", profile("", map[string]any{"table": "items", "only": "x"}), `unknown option "only"`),
		Entry("a missing required argument", profile("", map[string]any{"table": "needy", "arguments": map[string]any{"key": ""}}), `requires the argument "key"`),
		Entry("an order", query.Profile{Name: "rows", Order: query.Order{{Column: "name", Unique: true}}, Provider: query.ProviderConfig{Type: "fake", Options: items}}, "use ORDER BY in SQL"),
		Entry("a credential in place of a connection", query.Profile{Name: "rows", Provider: query.ProviderConfig{Type: "fake", Connection: "https://example.com", Options: items}}, "connection://"),
	)

	It("does not replace a built-in provider", func() {
		dir := GinkgoT().TempDir()
		Expect(datasourcetest.Install(dir, "http", "TestDatasources", "good")).To(Succeed())
		found := datasources.Discover(plugin.SearchPath{Dirs: dir})
		Expect(found).To(HaveLen(1))
		Expect(found[0].Problem).To(ContainSubstring("built in"))
	})

	It("does not register a plugin named outright over a built-in provider", func() {
		builtIn, err := query.GetProvider("http")
		Expect(err).NotTo(HaveOccurred())
		registry := datasource.Open(datasource.Options{Binaries: []plugin.Binary{{Type: "another", Path: "/nowhere"}, {Type: "http", Path: "/nowhere"}}})
		_, err = datasources.Register(registry)
		Expect(err).To(MatchError(ContainSubstring("provider http is built in")))
		Expect(query.GetProvider("http")).To(BeIdenticalTo(builtIn))
		_, err = query.GetProvider("another")
		Expect(err).To(HaveOccurred())
	})
})
