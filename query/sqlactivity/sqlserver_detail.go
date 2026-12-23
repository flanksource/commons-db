package sqlactivity

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrSessionNotFound reports a session the server no longer runs, or the
// reader's own session, which a read never samples.
var ErrSessionNotFound = errors.New("sql activity: session not found")

// SessionDetail is one SQL Server session read in depth: its request with
// every progress measurement, the tempdb space it holds, the transactions it
// has open per database, and the logs of those databases.
type SessionDetail struct {
	ServerTime   time.Time            `json:"serverTime"`
	Sample       Sample               `json:"sample"`
	TempDB       SessionTempDB        `json:"tempdb"`
	Transactions []SessionTransaction `json:"transactions"`
	Logs         []DatabaseLog        `json:"logs"`
	Rollback     bool                 `json:"rollback"`
}

// SessionTempDB is the tempdb space a session holds: pages its finished tasks
// and its running tasks allocated and have not deallocated, as bytes. The DMVs'
// counts are kept as read, so internal objects can read slightly negative while
// parallel tasks free pages another task's counter allocated.
type SessionTempDB struct {
	UserObjectBytes     int64 `json:"userObjectBytes"`
	InternalObjectBytes int64 `json:"internalObjectBytes"`
	TotalBytes          int64 `json:"totalBytes"`
}

// SessionTransaction is one database a session's transaction has touched.
type SessionTransaction struct {
	TransactionID    string    `json:"transactionId"`
	Name             string    `json:"name"`
	BeganAt          time.Time `json:"beganAt,omitzero"`
	State            string    `json:"state"`
	Database         string    `json:"database"`
	DatabaseState    string    `json:"databaseState"`
	LogRecords       int64     `json:"logRecords"`
	LogBytesUsed     int64     `json:"logBytesUsed"`
	LogBytesReserved int64     `json:"logBytesReserved"`
}

// DatabaseLog is a database's transaction log: its size and use from the
// Databases performance counters, null when the instance publishes none.
type DatabaseLog struct {
	Database      string `json:"database"`
	RecoveryModel string `json:"recoveryModel"`
	LogReuseWait  string `json:"logReuseWait"`
	LogSizeBytes  *int64 `json:"logSizeBytes"`
	LogUsedBytes  *int64 `json:"logUsedBytes"`
}

// sqlServerSessionDetail follows sqlServerActivity in the detail batch with
// three result sets for @session: its tempdb space, its transactions per
// database, and the logs of those databases and of the session's own.
const sqlServerSessionDetail = `
SELECT CAST(COALESCE(SUM(space.user_pages), 0) AS bigint) * 8192 AS user_object_bytes,
	CAST(COALESCE(SUM(space.internal_pages), 0) AS bigint) * 8192 AS internal_object_bytes
FROM (
	SELECT u.user_objects_alloc_page_count - u.user_objects_dealloc_page_count AS user_pages,
		u.internal_objects_alloc_page_count - u.internal_objects_dealloc_page_count AS internal_pages
	FROM sys.dm_db_session_space_usage AS u WHERE u.session_id = @session
	UNION ALL
	SELECT t.user_objects_alloc_page_count - t.user_objects_dealloc_page_count,
		t.internal_objects_alloc_page_count - t.internal_objects_dealloc_page_count
	FROM sys.dm_db_task_space_usage AS t WHERE t.session_id = @session
) AS space;
SELECT CONVERT(varchar(20), at.transaction_id) AS transaction_id, COALESCE(at.name, '') AS name,
	TODATETIMEOFFSET(at.transaction_begin_time, DATEPART(TZOFFSET, @sampled_at)) AS began_at, at.transaction_state,
	CASE dt.database_id WHEN 32767 THEN 'mssqlsystemresource' ELSE COALESCE(DB_NAME(dt.database_id), CONCAT('database ', dt.database_id)) END AS database_name,
	dt.database_transaction_state,
	dt.database_transaction_log_record_count, dt.database_transaction_log_bytes_used, dt.database_transaction_log_bytes_reserved
FROM sys.dm_tran_session_transactions AS stx
JOIN sys.dm_tran_active_transactions AS at ON at.transaction_id = stx.transaction_id
JOIN sys.dm_tran_database_transactions AS dt ON dt.transaction_id = at.transaction_id
WHERE stx.session_id = @session
ORDER BY at.transaction_id, dt.database_id;
SELECT d.name AS database_name, d.recovery_model_desc, d.log_reuse_wait_desc,
	CAST(size.cntr_value AS bigint) * 1024 AS log_size_bytes, CAST(used.cntr_value AS bigint) * 1024 AS log_used_bytes
FROM sys.databases AS d
LEFT JOIN sys.dm_os_performance_counters AS size ON size.object_name LIKE '%:Databases%'
	AND size.counter_name = 'Log File(s) Size (KB)' AND RTRIM(size.instance_name) = d.name
LEFT JOIN sys.dm_os_performance_counters AS used ON used.object_name LIKE '%:Databases%'
	AND used.counter_name = 'Log File(s) Used Size (KB)' AND RTRIM(used.instance_name) = d.name
WHERE d.database_id IN (
	SELECT dt.database_id FROM sys.dm_tran_session_transactions AS stx
	JOIN sys.dm_tran_database_transactions AS dt ON dt.transaction_id = stx.transaction_id WHERE stx.session_id = @session
	UNION SELECT s.database_id FROM sys.dm_exec_sessions AS s WHERE s.session_id = @session
	UNION SELECT r.database_id FROM sys.dm_exec_requests AS r WHERE r.session_id = @session)
ORDER BY d.name;`

// ReadSQLServerSessionDetail reads sessionID in depth through db, in one
// batch: the activity read with its age gates lifted, so every progress
// measurement is read at once, then tempdb, transactions and logs. db must
// hold VIEW SERVER STATE. A session that is gone is ErrSessionNotFound.
func ReadSQLServerSessionDetail(ctx context.Context, db *sql.DB, sessionID int64) (detail SessionDetail, err error) {
	if sessionID <= 0 {
		return detail, fmt.Errorf("sql server session detail: session id must be positive, got %d", sessionID)
	}
	rows, err := db.QueryContext(ctx, sqlServerActivity+sqlServerSessionDetail,
		sqlServerActivityArgs(Filter{Idle: true, SessionID: sessionID, SQLServerProgress: true}, 0, 0)...)
	if err != nil {
		return detail, fmt.Errorf("read sql server session %d detail: %w", sessionID, err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	snapshot, err := scanSQLServerSnapshot(rows)
	if err != nil {
		return detail, fmt.Errorf("read sql server session %d detail: %w", sessionID, err)
	}
	if len(snapshot.Rows) == 0 {
		return detail, fmt.Errorf("session %d: %w", sessionID, ErrSessionNotFound)
	}
	detail.ServerTime, detail.Sample = snapshot.ServerTime, longestRequest(snapshot.Rows)
	detail.Sample.Engine = EngineSQLServer
	detail.Sample.Derive(snapshot.ServerTime)
	if err := scanSessionDetailSets(rows, &detail); err != nil {
		return detail, fmt.Errorf("read sql server session %d detail: %w", sessionID, err)
	}
	detail.Rollback = sessionRollingBack(detail.Sample, detail.Transactions)
	return detail, nil
}

// longestRequest is the session's longest running request: a session with
// MARS runs several, one row each.
func longestRequest(rows []Sample) Sample {
	longest := rows[0]
	for _, row := range rows[1:] {
		if row.ElapsedMs > longest.ElapsedMs {
			longest = row
		}
	}
	return longest
}

func scanSessionDetailSets(rows *sql.Rows, detail *SessionDetail) (err error) {
	if err := nextResultSet(rows, "tempdb space"); err != nil {
		return err
	}
	if detail.TempDB, err = scanSessionTempDB(rows); err != nil {
		return err
	}
	if err := nextResultSet(rows, "transactions"); err != nil {
		return err
	}
	if detail.Transactions, err = scanSessionTransactions(rows); err != nil {
		return err
	}
	if err := nextResultSet(rows, "database logs"); err != nil {
		return err
	}
	detail.Logs, err = scanDatabaseLogs(rows)
	return err
}

func nextResultSet(rows *sql.Rows, name string) error {
	if !rows.NextResultSet() {
		return errors.Join(fmt.Errorf("session detail has no %s result set", name), rows.Err())
	}
	return nil
}

func scanSessionTempDB(rows *sql.Rows) (space SessionTempDB, err error) {
	if !rows.Next() {
		return space, errors.Join(fmt.Errorf("session detail tempdb space has no row"), rows.Err())
	}
	if err := rows.Scan(&space.UserObjectBytes, &space.InternalObjectBytes); err != nil {
		return space, fmt.Errorf("read tempdb space: %w", err)
	}
	if rows.Next() {
		return space, fmt.Errorf("session detail tempdb space has multiple rows")
	}
	space.TotalBytes = space.UserObjectBytes + space.InternalObjectBytes
	return space, rows.Err()
}

func scanSessionTransactions(rows *sql.Rows) ([]SessionTransaction, error) {
	transactions := []SessionTransaction{}
	for rows.Next() {
		var tx SessionTransaction
		var beganAt sql.NullTime
		var state, databaseState int64
		if err := rows.Scan(&tx.TransactionID, &tx.Name, &beganAt, &state, &tx.Database, &databaseState,
			&tx.LogRecords, &tx.LogBytesUsed, &tx.LogBytesReserved); err != nil {
			return nil, fmt.Errorf("read session transaction: %w", err)
		}
		tx.BeganAt, tx.State = nullTime(beganAt), sqlServerTransactionState(state)
		tx.DatabaseState = sqlServerDatabaseTransactionState(databaseState)
		transactions = append(transactions, tx)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read session transactions: %w", err)
	}
	return transactions, nil
}

func scanDatabaseLogs(rows *sql.Rows) ([]DatabaseLog, error) {
	logs := []DatabaseLog{}
	for rows.Next() {
		var log DatabaseLog
		if err := rows.Scan(&log.Database, &log.RecoveryModel, &log.LogReuseWait, &log.LogSizeBytes, &log.LogUsedBytes); err != nil {
			return nil, fmt.Errorf("read database log: %w", err)
		}
		logs = append(logs, log)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read database logs: %w", err)
	}
	return logs, nil
}

// sqlServerDatabaseTransactionState names
// sys.dm_tran_database_transactions.database_transaction_state.
func sqlServerDatabaseTransactionState(state int64) string {
	switch state {
	case 1:
		return "not initialized"
	case 3:
		return "initialized, no log"
	case 4:
		return "generated log"
	case 5:
		return "prepared"
	case 10:
		return "committed"
	case 11:
		return "rolled back"
	case 12:
		return "being committed"
	default:
		return fmt.Sprintf("unknown (%d)", state)
	}
}

// sessionRollingBack reports a session undoing work: a killed or rolling
// back request, or a transaction SQL Server reports as rolling back.
func sessionRollingBack(sample Sample, transactions []SessionTransaction) bool {
	switch strings.ToUpper(sample.Command) {
	case "ROLLBACK", "KILLED/ROLLBACK":
		return true
	}
	if strings.EqualFold(sample.State, "rollback") || sample.TransactionState == "rolling back" {
		return true
	}
	for _, tx := range transactions {
		if tx.State == "rolling back" {
			return true
		}
	}
	return false
}
