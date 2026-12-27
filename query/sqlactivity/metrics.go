package sqlactivity

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// Reading is what one server or database measured at a moment. Counters only
// grow while the server runs, so they mean something between two readings.
type Reading struct {
	Gauges   map[string]float64
	Counters map[string]float64
}

// Metrics is one reading of a whole server and of each of its databases.
type Metrics struct {
	Server    Reading
	Databases map[string]Reading
	// Unavailable are the groups of metrics that could not be read, such as
	// ones the login lacks a permission for, with why.
	Unavailable []string
}

type metricGroup struct {
	name string
	read func(context.Context, *sql.DB, *Metrics) error
}

var engineMetrics = map[string][]metricGroup{
	EnginePostgres: {{"databases", readPostgresDatabases}},
	EngineSQLServer: {
		{"cpu", readSQLServerCPU}, {"memory", readSQLServerMemory},
		{"io", readSQLServerIO}, {"counters", readSQLServerCounters},
	},
}

// ReadMetrics reads the server db is connected to. It fails only when nothing
// could be read: a group that cannot be is named in Unavailable.
func ReadMetrics(ctx context.Context, db *sql.DB, engine string) (Metrics, error) {
	groups, ok := engineMetrics[engine]
	if !ok {
		return Metrics{}, fmt.Errorf("sql metrics: engine %q is none of %s, %s", engine, EnginePostgres, EngineSQLServer)
	}
	metrics := Metrics{Server: newReading(), Databases: map[string]Reading{}}
	var failures []error
	for _, group := range groups {
		if err := group.read(ctx, db, &metrics); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", group.name, err))
			metrics.Unavailable = append(metrics.Unavailable, fmt.Sprintf("%s: %v", group.name, err))
		}
	}
	if len(failures) == len(groups) {
		return Metrics{}, fmt.Errorf("read %s metrics: %w", engine, errors.Join(failures...))
	}
	return metrics, nil
}

func newReading() Reading {
	return Reading{Gauges: map[string]float64{}, Counters: map[string]float64{}}
}

// Since is what each reading measured since previous, by database, with the
// whole server under the empty name. The server's rates are its databases'
// added up, so one dropped between the readings does not look like a restart.
func (m Metrics) Since(previous Metrics, elapsed time.Duration) map[string]map[string]float64 {
	measured := map[string]map[string]float64{}
	total := m.Server.rates(previous.Server, elapsed)
	for name, database := range m.Databases {
		rates := database.rates(previous.Databases[name], elapsed)
		for counter, rate := range rates {
			total[counter] += rate
		}
		measured[name] = database.values(rates)
	}
	measured[""] = m.Server.values(total)
	return measured
}

// Since is the reading's gauges with its counters as rates since previous.
func (r Reading) Since(previous Reading, elapsed time.Duration) map[string]float64 {
	return r.values(r.rates(previous, elapsed))
}

// rates are the counters per second since previous. A counter previous lacks,
// or that a restart set back, has none.
func (r Reading) rates(previous Reading, elapsed time.Duration) map[string]float64 {
	rates := map[string]float64{}
	if elapsed <= 0 {
		return rates
	}
	for name, value := range r.Counters {
		if before, ok := previous.Counters[name]; ok && value >= before {
			rates[name] = (value - before) / elapsed.Seconds()
		}
	}
	return rates
}

// values are the gauges and rates, with latency and cache hits worked out from
// the rates that serve only for that.
func (r Reading) values(rates map[string]float64) map[string]float64 {
	values := map[string]float64{}
	maps.Copy(values, r.Gauges)
	derive := func(into, part string, whole, scale float64) {
		if value, ok := rates[part]; ok && whole > 0 {
			values[into] = value / whole * scale
		}
	}
	derive("io.readLatency", "io.readStall", rates["io.reads"], 1)
	derive("io.writeLatency", "io.writeStall", rates["io.writes"], 1)
	derive("cache.hit", "blocks.hit", rates["blocks.hit"]+rates["blocks.read"], 100)
	for name, rate := range rates {
		if !slices.Contains([]string{"io.readStall", "io.writeStall", "blocks.hit", "blocks.read"}, name) {
			values[name] = rate
		}
	}
	return values
}

const postgresDatabaseStats = pollMarker + `
SELECT datname, numbackends, xact_commit + xact_rollback, blks_read, blks_hit,
	tup_returned, tup_inserted + tup_updated + tup_deleted, temp_bytes, deadlocks,
	current_setting('max_connections')::bigint
FROM pg_stat_database WHERE datname IS NOT NULL`

func readPostgresDatabases(ctx context.Context, db *sql.DB, metrics *Metrics) (err error) {
	rows, err := db.QueryContext(ctx, postgresDatabaseStats)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	var connections, limit float64
	for rows.Next() {
		var name string
		var backends, transactions, read, hit, rowsRead, rowsWritten, temp, deadlocks float64
		if err := rows.Scan(&name, &backends, &transactions, &read, &hit, &rowsRead, &rowsWritten, &temp, &deadlocks, &limit); err != nil {
			return err
		}
		metrics.Databases[name] = Reading{Gauges: map[string]float64{}, Counters: map[string]float64{
			"transactions": transactions, "blocks.read": read, "blocks.hit": hit, "rows.read": rowsRead,
			"rows.written": rowsWritten, "temp.bytes": temp, "deadlocks": deadlocks,
		}}
		metrics.Databases[name].Gauges["connections"] = backends
		connections += backends
	}
	metrics.Server.Gauges["connections"] = connections
	if limit > 0 {
		metrics.Server.Gauges["connections.percent"] = connections / limit * 100
	}
	return rows.Err()
}

// The scheduler monitor takes one processor sample a minute.
const sqlServerCPU = pollMarker + `
SELECT latest.record.value('(./Record/SchedulerMonitorEvent/SystemHealth/ProcessUtilization)[1]', 'int'),
	latest.record.value('(./Record/SchedulerMonitorEvent/SystemHealth/SystemIdle)[1]', 'int')
FROM (SELECT TOP (1) CONVERT(xml, record) AS record FROM sys.dm_os_ring_buffers
	WHERE ring_buffer_type = N'RING_BUFFER_SCHEDULER_MONITOR' AND record LIKE '%<SystemHealth>%'
	ORDER BY [timestamp] DESC) AS latest`

func readSQLServerCPU(ctx context.Context, db *sql.DB, metrics *Metrics) error {
	var process, idle float64
	if err := db.QueryRowContext(ctx, sqlServerCPU).Scan(&process, &idle); err != nil {
		return err
	}
	metrics.Server.Gauges["cpu.percent"] = process
	// SQL Server on Linux reports no idle time, which is not a busy machine.
	if idle > 0 {
		metrics.Server.Gauges["cpu.other"] = max(100-idle-process, 0)
	}
	return nil
}

const sqlServerMemory = pollMarker + `
SELECT p.physical_memory_in_use_kb, m.total_physical_memory_kb, m.available_physical_memory_kb
FROM sys.dm_os_process_memory AS p CROSS JOIN sys.dm_os_sys_memory AS m`

func readSQLServerMemory(ctx context.Context, db *sql.DB, metrics *Metrics) error {
	var used, total, available float64
	if err := db.QueryRowContext(ctx, sqlServerMemory).Scan(&used, &total, &available); err != nil {
		return err
	}
	metrics.Server.Gauges["memory.used"] = used * 1024
	if total > 0 {
		metrics.Server.Gauges["memory.percent"] = (total - available) / total * 100
	}
	return nil
}

const sqlServerIO = pollMarker + `
SELECT COALESCE(DB_NAME(database_id), ''), SUM(num_of_reads), SUM(num_of_writes), SUM(num_of_bytes_read),
	SUM(num_of_bytes_written), SUM(io_stall_read_ms), SUM(io_stall_write_ms)
FROM sys.dm_io_virtual_file_stats(NULL, NULL) GROUP BY database_id`

func readSQLServerIO(ctx context.Context, db *sql.DB, metrics *Metrics) (err error) {
	rows, err := db.QueryContext(ctx, sqlServerIO)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var name string
		var reads, writes, readBytes, writeBytes, readStall, writeStall float64
		if err := rows.Scan(&name, &reads, &writes, &readBytes, &writeBytes, &readStall, &writeStall); err != nil {
			return err
		}
		metrics.Databases[name] = Reading{Gauges: map[string]float64{}, Counters: map[string]float64{
			"io.reads": reads, "io.writes": writes, "io.readBytes": readBytes, "io.writeBytes": writeBytes,
			"io.readStall": readStall, "io.writeStall": writeStall,
		}}
	}
	return rows.Err()
}

const sqlServerCounters = pollMarker + `
SELECT RTRIM(counter_name), cntr_value FROM sys.dm_os_performance_counters
WHERE counter_name IN (N'Batch Requests/sec', N'User Connections')`

func readSQLServerCounters(ctx context.Context, db *sql.DB, metrics *Metrics) (err error) {
	rows, err := db.QueryContext(ctx, sqlServerCounters)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var name string
		var value float64
		if err := rows.Scan(&name, &value); err != nil {
			return err
		}
		switch strings.TrimSpace(name) {
		case "Batch Requests/sec":
			metrics.Server.Counters["batches"] = value
		case "User Connections":
			metrics.Server.Gauges["connections"] = value
		}
	}
	return rows.Err()
}
