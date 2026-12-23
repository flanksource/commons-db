package search_test

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/flanksource/clicky/cache/collection"
	"github.com/flanksource/clicky/cache/collection/textindex"
	"github.com/flanksource/clicky/cache/collection/textindex/textindextest"
	sqlite "github.com/flanksource/commons-db/internal/gormsqlite"
	"github.com/flanksource/commons-db/search"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gorm.io/driver/sqlserver"
	"gorm.io/gorm"
)

type item struct {
	Env   string `json:"env"`
	ID    string `json:"id"`
	Kind  string `json:"kind" index:"-"`
	Title string `json:"title" search:"title"`
}

func itemHit(i item) search.Hit { return search.Hit{ID: i.ID, Title: i.Title, Subtitle: i.Kind} }

var _ = Describe("CollectionSource", func() {
	ctx := context.Background()
	var items *collection.Collection[item]
	BeforeEach(func() {
		var err error
		items, err = collection.New(ctx, collection.Options[item]{
			Namespace: "items", ID: func(i item) string { return i.ID }, Scope: func(i item) string { return i.Env }, TTL: time.Hour, OnError: func(error) {},
		})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(items.Close(ctx)).To(Succeed()) })
		for _, i := range []item{{"dev", "z", "plan", "Billing Plan"}, {"dev", "a", "plan", "Old Billing"}, {"dev", "m", "rule", "BillingRule"}, {"qa", "q", "plan", "Billing QA"}} {
			Expect(items.Put(ctx, i)).To(Succeed())
		}
	})
	plans := func() search.Source {
		return search.CollectionSource[item]{Collection: items, SourceKind: "plan", Scope: "dev", Filters: map[string][]string{"kind": {"plan"}}, Hit: itemHit}
	}

	It("answers its scope and filters in the collection's order, as a kind of its own", func() {
		result := search.Search(ctx, []search.Source{plans()}, search.Options{Text: "%billing%"})
		Expect(result).To(Equal(search.Result{
			Hits: []search.Hit{
				{Kind: "plan", Source: "plan", ID: "z", Title: "Billing Plan", Subtitle: "plan", Record: item{"dev", "z", "plan", "Billing Plan"}},
				{Kind: "plan", Source: "plan", ID: "a", Title: "Old Billing", Subtitle: "plan", Record: item{"dev", "a", "plan", "Old Billing"}},
			},
			Sources: []search.SourceResult{{Name: "plan", Kind: "plan", Hits: 2}},
		}))
	})

	It("matches misspelled words only when asked to", func() {
		Expect(search.Search(ctx, []search.Source{plans()}, search.Options{Text: "biling"}).Hits).To(BeEmpty())
		Expect(search.Search(ctx, []search.Source{plans()}, search.Options{Text: "biling", Approximate: true}).Hits).To(HaveLen(2))
	})

	It("honours the limit, the kinds asked and a refusal", func() {
		Expect(search.Search(ctx, []search.Source{plans()}, search.Options{Text: "%billing%", Limit: 1}).Hits).To(HaveLen(1))
		Expect(search.Search(ctx, []search.Source{plans()}, search.Options{Text: "%billing%", Kinds: []search.Kind{search.KindIssue}}).Sources[0].Skipped).To(Equal("kind not requested"))
		refused := search.Search(ctx, []search.Source{plans()}, search.Options{Text: "%billing%", Authorize: func(context.Context, search.Kind) error { return errors.New("needs read") }})
		Expect([]any{refused.Hits, refused.Sources[0].Skipped}).To(Equal([]any{[]search.Hit{}, "not authorized: needs read"}))
	})
})

var _ = DescribeTable("Matches",
	func(text string, want bool) {
		Expect(search.Matches(text, "ACME-102", "Fix overlay rounding")).To(Equal(want))
	},
	Entry("a substring", "LAY ROUND", true),
	Entry("a pattern with a gap", "fix%round", true),
	Entry("a pattern out of order", "round%fix", false),
	Entry("a pattern across values", "acme%round", false),
	Entry("wildcards alone", "%%", false),
	Entry("blank", " ", false),
)

var _ = Describe("SQLIndex", func() {
	index := func(db *gorm.DB) search.SQLIndex {
		return search.SQLIndex{
			Base: func(context.Context, string) (*gorm.DB, error) { return db.Table("docs"), nil },
			ID:   "docs.id", Columns: []search.SQLColumn{{Expr: "docs.title", Title: true}, {Expr: "docs.subtitle"}},
			Filters: map[string]string{"kind": "docs.kind"},
		}
	}

	Describe("on SQLite", func() {
		textindextest.Specs(func() textindextest.Subject {
			db, err := gorm.Open(sqlite.Open(filepath.Join(GinkgoT().TempDir(), "docs.db")), &gorm.Config{})
			Expect(err).NotTo(HaveOccurred())
			raw, err := db.DB()
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(raw.Close)
			Expect(db.Exec("CREATE TABLE docs (id TEXT PRIMARY KEY, kind TEXT, title TEXT, subtitle TEXT)").Error).To(Succeed())
			searcher, err := index(db).Open("")
			Expect(err).NotTo(HaveOccurred())
			return textindextest.Subject{Searcher: searcher, Load: func(records []textindextest.Record) {
				Expect(db.Exec("DELETE FROM docs").Error).To(Succeed())
				for _, r := range records {
					Expect(db.Exec("INSERT INTO docs VALUES (?, ?, ?, ?)", r.ID, r.Kind, r.Fields[0].Text, r.Fields[1].Text).Error).To(Succeed())
				}
			}}
		})
	})

	It("binds and escapes the text, filters and limit for SQL Server", func() {
		db, err := gorm.Open(sqlserver.Open(""), &gorm.Config{DryRun: true, DisableAutomaticPing: true})
		Expect(err).NotTo(HaveOccurred())
		var statement *gorm.Statement
		Expect(db.Callback().Row().After("gorm:row").Register("capture", func(tx *gorm.DB) { statement = tx.Statement })).To(Succeed())
		Expect(db.Callback().Query().After("gorm:query").Register("capture", func(tx *gorm.DB) { statement = tx.Statement })).To(Succeed())
		searcher, err := index(db).Open("")
		Expect(err).NotTo(HaveOccurred())

		_, err = searcher.Search(context.Background(), textindex.Query{Text: textindex.Parse("%a_[b%c!"), Filters: map[string][]string{"kind": {"pl*", "!plan"}}, Limit: 20})
		Expect(err).To(MatchError(ContainSubstring("dry run mode unsupported")), "the statement is built, then not run")
		Expect(statement.SQL.String()).To(Equal(`SELECT docs.id FROM "docs" WHERE ((LOWER(docs.title) LIKE @p1 ESCAPE '!' OR LOWER(docs.subtitle) LIKE @p2 ESCAPE '!'))` +
			` AND (((docs.kind IS NULL OR NOT (LOWER(docs.kind) = @p3)) AND ((LOWER(docs.kind) LIKE @p4 ESCAPE '!'))))` +
			` ORDER BY CASE WHEN (LOWER(docs.title) LIKE @p5 ESCAPE '!') THEN 0 ELSE 1 END, LOWER(docs.title) COLLATE Latin1_General_BIN2, docs.id COLLATE Latin1_General_BIN2 OFFSET 0 ROW FETCH NEXT 21 ROWS ONLY`))
		Expect(statement.Vars).To(Equal([]any{"%a!_![b%c!!%", "%a!_![b%c!!%", "plan", "pl%", "%a!_![b%c!!%"}))
	})

	Describe("text without a wildcard", func() {
		It("is not supported without prefix columns, nor when approximate", func() {
			plain, prefixed := index(nil), index(nil)
			prefixed.Prefixes = []string{"docs.title"}
			supported := []bool{}
			for _, i := range []search.SQLIndex{plain, prefixed} {
				searcher, err := i.Open("")
				Expect(err).NotTo(HaveOccurred())
				for _, text := range []textindex.Text{textindex.Parse("ab"), textindex.Parse("ab").Approximate(), textindex.Parse("%ab")} {
					supported = append(supported, searcher.Supports(textindex.Query{Text: text}))
				}
			}
			Expect(supported).To(Equal([]bool{false, false, true, true, false, true}))
		})

		It("matches the start of a prefix column, bare so an index of it serves", func() {
			db, err := gorm.Open(sqlserver.Open(""), &gorm.Config{DryRun: true, DisableAutomaticPing: true})
			Expect(err).NotTo(HaveOccurred())
			var statement *gorm.Statement
			Expect(db.Callback().Row().After("gorm:row").Register("capture", func(tx *gorm.DB) { statement = tx.Statement })).To(Succeed())
			Expect(db.Callback().Query().After("gorm:query").Register("capture", func(tx *gorm.DB) { statement = tx.Statement })).To(Succeed())
			prefixed := index(db)
			prefixed.Prefixes = []string{"docs.title", "docs.code"}
			searcher, err := prefixed.Open("")
			Expect(err).NotTo(HaveOccurred())
			_, err = searcher.Search(context.Background(), textindex.Query{Text: textindex.Parse(" O'Neil_  X "), Limit: 5})
			Expect(err).To(MatchError(ContainSubstring("dry run mode unsupported")), "the statement is built, then not run")
			Expect(statement.SQL.String()).To(Equal(`SELECT docs.id FROM "docs" WHERE (docs.title LIKE @p1 ESCAPE '!' OR docs.code LIKE @p2 ESCAPE '!')` +
				` ORDER BY LOWER(docs.title) COLLATE Latin1_General_BIN2, docs.id COLLATE Latin1_General_BIN2 OFFSET 0 ROW FETCH NEXT 6 ROWS ONLY`))
			Expect(statement.Vars).To(Equal([]any{"O'Neil!_ X%", "O'Neil!_ X%"}))
		})
	})

	It("answers a repeated search from memory until its TTL, each filter and limit apart", func() {
		db, err := gorm.Open(sqlite.Open(filepath.Join(GinkgoT().TempDir(), "docs.db")), &gorm.Config{})
		Expect(err).NotTo(HaveOccurred())
		raw, err := db.DB()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(raw.Close)
		Expect(db.Exec("CREATE TABLE docs (id TEXT PRIMARY KEY, kind TEXT, title TEXT, subtitle TEXT)").Error).To(Succeed())
		Expect(db.Exec("INSERT INTO docs VALUES ('1', 'plan', 'Life', '')").Error).To(Succeed())
		cached := index(db)
		cached.Prefixes, cached.TTL = []string{"docs.title"}, 100*time.Millisecond
		searcher, err := cached.Open("")
		Expect(err).NotTo(HaveOccurred())
		ids := func(q textindex.Query) []string {
			GinkgoHelper()
			result, err := searcher.Search(context.Background(), q)
			Expect(err).NotTo(HaveOccurred())
			return result.IDs
		}
		life := textindex.Query{Text: textindex.Parse("life")}
		Expect(ids(life)).To(Equal([]string{"1"}))
		Expect(db.Exec("INSERT INTO docs VALUES ('2', 'plan', 'Life 2', '')").Error).To(Succeed())
		Expect(ids(life)).To(Equal([]string{"1"}))
		Expect(ids(textindex.Query{Text: life.Text, Filters: map[string][]string{"kind": {"plan"}}})).To(Equal([]string{"1", "2"}))
		Expect(ids(textindex.Query{Text: life.Text, Limit: 9})).To(Equal([]string{"1", "2"}))
		Eventually(func() []string { return ids(life) }).Should(Equal([]string{"1", "2"}))
	})

	It("refuses a filter it has no column for", func() {
		db, err := gorm.Open(sqlserver.Open(""), &gorm.Config{DryRun: true, DisableAutomaticPing: true})
		Expect(err).NotTo(HaveOccurred())
		searcher, err := index(db).Open("")
		Expect(err).NotTo(HaveOccurred())
		_, err = searcher.Search(context.Background(), textindex.Query{Text: textindex.Parse("%ab"), Filters: map[string][]string{"status": {"01"}}})
		Expect(err).To(MatchError(ContainSubstring(`no column for filter "status"`)))
	})
})
