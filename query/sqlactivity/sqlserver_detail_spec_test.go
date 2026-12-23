package sqlactivity

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var (
	tempDBColumns      = []string{"user_object_bytes", "internal_object_bytes"}
	transactionColumns = []string{"transaction_id", "name", "began_at", "transaction_state", "database_name",
		"database_transaction_state", "log_records", "log_bytes_used", "log_bytes_reserved"}
	databaseLogColumns = []string{"database_name", "recovery_model", "log_reuse_wait", "log_size_bytes", "log_used_bytes"}
)

func detailSampleRow(command string) []driver.Value {
	return []driver.Value{61, 0, 0, "OIPA", "agent", "SQLAgent", "db01", "running", command, "", "", 0,
		started(time.Hour), started(2 * time.Hour), time.Hour.Milliseconds(), 1_000, 10, 0, 0, 0, 1, nil, "DELETE FROM AsActivity",
		nil, nil, "77", 2, 0, nil, 400, 16_384, 8_192, 0, nil, nil}
}

func expectDetailBatch(mock sqlmock.Sqlmock, sessionID int64, sample []driver.Value) *sqlmock.ExpectedQuery {
	activity := sqlmock.NewRows(sqlServerColumns)
	if sample != nil {
		activity.AddRow(sample...)
	}
	return mock.ExpectQuery("commons-db:sqlactivity").
		WithArgs(sql.Named("idle", true), sql.Named("session", sessionID), sql.Named("progress", true),
			sql.Named("progress_ms", int64(0)), sql.Named("details_ms", int64(0))).
		WillReturnRows(sqlmock.NewRows([]string{"sampled_at"}).AddRow(serverTime), activity,
			sqlmock.NewRows(tempDBColumns).AddRow(3*8192, 5*8192),
			sqlmock.NewRows(transactionColumns).
				AddRow("77", "user_transaction", started(2*time.Hour), 7, "OIPA", 4, 400, 16_384, 8_192).
				AddRow("77", "user_transaction", started(2*time.Hour), 7, "tempdb", 99, 2, 512, 0),
			sqlmock.NewRows(databaseLogColumns).
				AddRow("OIPA", "FULL", "ACTIVE_TRANSACTION", 1<<30, 1<<29).
				AddRow("tempdb", "SIMPLE", "NOTHING", nil, nil))
}

var _ = Describe("SQL Server session detail", func() {
	It("reads the session's sample, tempdb, per-database transactions and logs in one batch", func() {
		pool, mock := mockDB(sqlmock.QueryMatcherRegexp)
		expectDetailBatch(mock, 61, detailSampleRow("DELETE"))

		got, err := ReadSQLServerSessionDetail(context.Background(), pool, 61)
		Expect(err).NotTo(HaveOccurred())
		Expect(got.Sample.SessionID).To(Equal(int64(61)))
		Expect(got.Sample.Engine).To(Equal(EngineSQLServer))
		Expect(got.Sample.TransactionMs).To(Equal(float64(2 * time.Hour / time.Millisecond)))
		got.Sample = Sample{}
		Expect(got).To(Equal(SessionDetail{
			ServerTime: serverTime,
			TempDB:     SessionTempDB{UserObjectBytes: 3 * 8192, InternalObjectBytes: 5 * 8192, TotalBytes: 8 * 8192},
			Transactions: []SessionTransaction{
				{TransactionID: "77", Name: "user_transaction", BeganAt: started(2 * time.Hour), State: "rolling back", Database: "OIPA",
					DatabaseState: "generated log", LogRecords: 400, LogBytesUsed: 16_384, LogBytesReserved: 8_192},
				{TransactionID: "77", Name: "user_transaction", BeganAt: started(2 * time.Hour), State: "rolling back", Database: "tempdb",
					DatabaseState: "unknown (99)", LogRecords: 2, LogBytesUsed: 512},
			},
			Logs: []DatabaseLog{
				{Database: "OIPA", RecoveryModel: "FULL", LogReuseWait: "ACTIVE_TRANSACTION", LogSizeBytes: new(int64(1 << 30)), LogUsedBytes: new(int64(1 << 29))},
				{Database: "tempdb", RecoveryModel: "SIMPLE", LogReuseWait: "NOTHING"},
			},
			Rollback: true,
		}))
		Expect(mock.ExpectationsWereMet()).To(Succeed())
	})

	It("marshals empty transactions and logs as arrays, not null", func() {
		body, err := json.Marshal(SessionDetail{ServerTime: serverTime, Transactions: []SessionTransaction{}, Logs: []DatabaseLog{}})
		Expect(err).NotTo(HaveOccurred())
		Expect(string(body)).To(ContainSubstring(`"transactions":[]`))
		Expect(string(body)).To(ContainSubstring(`"logs":[]`))
		Expect(string(body)).To(ContainSubstring(`"tempdb":{"userObjectBytes":0,"internalObjectBytes":0,"totalBytes":0}`))
	})

	It("reports a session that is gone as ErrSessionNotFound", func() {
		pool, mock := mockDB(sqlmock.QueryMatcherRegexp)
		expectDetailBatch(mock, 404, nil)
		_, err := ReadSQLServerSessionDetail(context.Background(), pool, 404)
		Expect(err).To(MatchError(ErrSessionNotFound))
		Expect(err).To(MatchError(ContainSubstring("session 404")))
	})

	It("refuses a session id that is not positive without querying", func() {
		pool, mock := mockDB(sqlmock.QueryMatcherRegexp)
		_, err := ReadSQLServerSessionDetail(context.Background(), pool, 0)
		Expect(err).To(MatchError(ContainSubstring("session id must be positive")))
		Expect(mock.ExpectationsWereMet()).To(Succeed())
	})

	DescribeTable("names database transaction states",
		func(code int64, expected string) { Expect(sqlServerDatabaseTransactionState(code)).To(Equal(expected)) },
		Entry("not initialized", int64(1), "not initialized"),
		Entry("no log yet", int64(3), "initialized, no log"),
		Entry("generated log", int64(4), "generated log"),
		Entry("rolled back", int64(11), "rolled back"),
		Entry("being committed", int64(12), "being committed"),
		Entry("unknown", int64(2), "unknown (2)"),
	)

	DescribeTable("derives rollback",
		func(sample Sample, transactions []SessionTransaction, expected bool) {
			Expect(sessionRollingBack(sample, transactions)).To(Equal(expected))
		},
		Entry("killed session", Sample{Command: "KILLED/ROLLBACK"}, nil, true),
		Entry("rollback command", Sample{Command: "rollback"}, nil, true),
		Entry("request state", Sample{Command: "DELETE", State: "rollback"}, nil, true),
		Entry("transaction rolling back", Sample{Command: "DELETE"}, []SessionTransaction{{State: "active"}, {State: "rolling back"}}, true),
		Entry("active work", Sample{Command: "DELETE", State: "running"}, []SessionTransaction{{State: "active"}}, false),
	)
})
