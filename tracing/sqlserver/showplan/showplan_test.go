package showplan

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestShowplan(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "SQL Server Showplan")
}

// queryRows stands up a sqlmock result set with the given columns/rows and
// hands back the *sql.Rows that scanShowplanRows would receive.
func queryRows(columns []string, rows ...[]driver.Value) *sql.Rows {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(func() { _ = db.Close() })

	result := sqlmock.NewRows(columns)
	for _, row := range rows {
		result = result.AddRow(row...)
	}
	mock.ExpectQuery("plan").WillReturnRows(result)

	out, err := db.Query("plan")
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(func() { _ = out.Close() })
	return out
}

var _ = Describe("scanShowplanRows", func() {
	It("returns the single XML payload SHOWPLAN_XML produces", func() {
		const planXML = "<ShowPlanXML><BatchSequence/></ShowPlanXML>"
		got, err := scanShowplanRows(queryRows(
			[]string{"Microsoft SQL Server 2005 XML Showplan"},
			[]driver.Value{planXML},
		))
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(Equal(planXML))
	})

	It("joins every line SHOWPLAN_TEXT produces rather than only the first", func() {
		got, err := scanShowplanRows(queryRows(
			[]string{"StmtText"},
			[]driver.Value{"  |--Nested Loops(Inner Join)"},
			[]driver.Value{"       |--Table Scan(OBJECT:([AsClientActivity]))"},
			[]driver.Value{"       |--Clustered Index Seek(OBJECT:([AsActivity]))"},
		))
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(ContainSubstring("Nested Loops"))
		Expect(got).To(ContainSubstring("Table Scan"))
		Expect(got).To(ContainSubstring("Clustered Index Seek"))
	})

	// A wide result set means SHOWPLAN was not active on the connection, so the
	// statement was executed for real. That must be reported as such, not as the
	// driver's "expected N destination arguments in Scan" mismatch.
	It("reports that the statement executed when the result set is not a plan", func() {
		_, err := scanShowplanRows(queryRows(
			[]string{"ActivityGUID", "TransactionGUID", "StatusCode"},
			[]driver.Value{"guid", "txn", "02"},
		))
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("SHOWPLAN was not in effect"))
		Expect(err.Error()).To(ContainSubstring("executed rather than planned"))
	})

	It("fails when SHOWPLAN returns no rows at all", func() {
		_, err := scanShowplanRows(queryRows([]string{"StmtText"}))
		Expect(err).To(MatchError(ContainSubstring("no plan returned")))
	})
})

var _ = Describe("groupDigits", func() {
	It("separates thousands so large read counts stay readable", func() {
		Expect(groupDigits(0)).To(Equal("0"))
		Expect(groupDigits(999)).To(Equal("999"))
		Expect(groupDigits(1000)).To(Equal("1,000"))
		Expect(groupDigits(64292)).To(Equal("64,292"))
		Expect(groupDigits(4086745138)).To(Equal("4,086,745,138"))
		Expect(groupDigits(-1234)).To(Equal("-1,234"))
	})
})

var _ = Describe("staleStats", func() {
	It("keeps only statistics that changed or were partially sampled", func() {
		in := []PlanStatsUsed{
			{Statistics: "fresh", SamplingPercent: 100},
			{Statistics: "modified", SamplingPercent: 100, ModificationCount: 42},
			{Statistics: "sampled", SamplingPercent: 7.9},
		}
		var names []string
		for _, s := range staleStats(in) {
			names = append(names, s.Statistics)
		}
		Expect(names).To(Equal([]string{"modified", "sampled"}))
	})
})

var _ = Describe("padRight", func() {
	It("pads short strings and leaves long ones alone", func() {
		Expect(padRight("ab", 5)).To(Equal("ab   "))
		Expect(padRight("abcdef", 3)).To(Equal("abcdef"))
		Expect(strings.TrimSpace(padRight("x", 4))).To(Equal("x"))
	})
})

var _ = Describe("Estimated plans", func() {
	DescribeTable("rejects non-plannable input before enabling SHOWPLAN", func(statement string) {
		db, _, err := sqlmock.New()
		Expect(err).NotTo(HaveOccurred())
		defer db.Close()
		_, err = ExplainPlan(context.Background(), db, ExplainRequest{SQL: statement})
		Expect(err).To(MatchError(ContainSubstring("expected one query or DML statement")))
	},
		Entry("multiple statements", "SELECT 1; SELECT 2"),
		Entry("statements without a separator", "SELECT 1 DELETE FROM t"),
		Entry("session control", "SET SHOWPLAN_XML OFF"),
		Entry("procedure call", "EXEC dbo.refresh_cache"),
		Entry("schema change", "DROP TABLE t"),
		Entry("incomplete statement", "SELECT * FROM"),
	)

	// The plan shown must be the statement's own, so what steers the optimizer
	// has to survive regeneration.
	DescribeTable("keeps what shapes the plan", func(statement string, kept ...string) {
		planned, err := planStatement(statement)
		Expect(err).NotTo(HaveOccurred())
		for _, fragment := range kept {
			Expect(strings.ToUpper(planned)).To(ContainSubstring(fragment))
		}
	},
		Entry("table hints", "SELECT a FROM t WITH (NOLOCK, INDEX(ix_a)) WHERE a = 1", "NOLOCK", "IX_A"),
		Entry("query options", "SELECT a FROM t OPTION (RECOMPILE, MAXDOP 1)", "RECOMPILE", "MAXDOP"),
		Entry("join hints", "SELECT t.a FROM t INNER HASH JOIN u ON t.a = u.a", "HASH JOIN"),
		Entry("a common table expression", "WITH c AS (SELECT a FROM t) SELECT TOP 5 a FROM c ORDER BY a", "WITH C AS", "TOP 5", "ORDER BY"),
		Entry("cross apply", "SELECT t.a, x.b FROM t CROSS APPLY (SELECT TOP 1 b FROM u WHERE u.a = t.a) x", "CROSS APPLY"),
		Entry("bracketed names", "SELECT [order id] FROM [dbo].[my table]", "[ORDER ID]", "[MY TABLE]"),
		Entry("an update from a join", "UPDATE t SET a = u.a FROM t JOIN u ON u.id = t.id", "UPDATE", "FROM", "JOIN"),
	)

	It("keeps parameters bound and semicolons inside literals", func() {
		db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
		Expect(err).NotTo(HaveOccurred())
		defer db.Close()
		mock.ExpectExec("SET SHOWPLAN_TEXT ON").WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery("SELECT @p1, 'a;b'").WithArgs("data").WillReturnRows(sqlmock.NewRows([]string{"StmtText"}).AddRow("Constant Scan"))
		mock.ExpectExec("SET SHOWPLAN_TEXT OFF").WillReturnResult(sqlmock.NewResult(0, 0))
		plan, err := ExplainPlan(context.Background(), db, ExplainRequest{SQL: "select @p1, 'a;b';", Format: "text", Args: []any{"data"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(plan).To(Equal("Constant Scan"))
		Expect(mock.ExpectationsWereMet()).To(Succeed())
	})

	It("discards the dedicated connection on reset failure", func() {
		db, mock, err := sqlmock.New()
		Expect(err).NotTo(HaveOccurred())
		defer db.Close()
		mock.ExpectExec("SET SHOWPLAN_XML ON").WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery("SELECT 1").WillReturnRows(sqlmock.NewRows([]string{"XML"}).AddRow("<ShowPlanXML/>"))
		mock.ExpectExec("SET SHOWPLAN_XML OFF").WillReturnError(errors.New("reset failed"))
		plan, err := ExplainPlan(context.Background(), db, ExplainRequest{SQL: "select 1"})
		Expect(err).To(MatchError(ContainSubstring("reset failed")))
		Expect(plan).To(BeEmpty())
		Expect(mock.ExpectationsWereMet()).To(Succeed())
		Expect(db.Stats().OpenConnections).To(BeZero())
	})
})
