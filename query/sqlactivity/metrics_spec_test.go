package sqlactivity

import (
	"context"
	"errors"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("server metrics", func() {
	databaseStats := []string{"datname", "backends", "transactions", "blocks_read", "blocks_hit", "rows_read", "rows_written", "temp_bytes", "deadlocks", "max_connections"}

	It("reads Postgres per database", func() {
		pool, mock := mockDB(sqlmock.QueryMatcherRegexp)
		mock.ExpectQuery(`FROM pg_stat_database`).WillReturnRows(sqlmock.NewRows(databaseStats).
			AddRow("orders", 6, 100, 10, 90, 500, 20, 0, 1, 100).
			AddRow("billing", 4, 50, 0, 10, 100, 5, 0, 0, 100))
		got, err := ReadMetrics(context.Background(), pool, EnginePostgres)
		Expect(err).NotTo(HaveOccurred())
		Expect(got.Server.Gauges).To(Equal(map[string]float64{"connections": 10, "connections.percent": 10}))
		Expect(got.Server.Counters).To(BeEmpty())
		Expect(got.Databases["billing"].Counters).To(HaveKeyWithValue("transactions", 50.0))
		Expect(got.Databases["orders"].Gauges).To(Equal(map[string]float64{"connections": 6}))
		Expect(got.Unavailable).To(BeEmpty())
	})

	expectSQLServer := func(mock sqlmock.Sqlmock, memory error) {
		mock.ExpectQuery(`dm_os_ring_buffers`).WillReturnRows(sqlmock.NewRows([]string{"sql", "idle"}).AddRow(30, 60))
		if memory != nil {
			mock.ExpectQuery(`dm_os_process_memory`).WillReturnError(memory)
		} else {
			mock.ExpectQuery(`dm_os_process_memory`).WillReturnRows(sqlmock.NewRows([]string{"used", "total", "available"}).AddRow(2048, 8192, 2048))
		}
		mock.ExpectQuery(`dm_io_virtual_file_stats`).WillReturnRows(sqlmock.NewRows([]string{"name", "reads", "writes", "read_bytes", "write_bytes", "read_stall", "write_stall"}).
			AddRow("orders", 10, 20, 1000, 2000, 50, 60).AddRow("tempdb", 1, 2, 100, 200, 5, 6))
		mock.ExpectQuery(`dm_os_performance_counters`).WillReturnRows(sqlmock.NewRows([]string{"counter_name", "cntr_value"}).
			AddRow("Batch Requests/sec    ", 900).AddRow("User Connections   ", 12))
	}

	It("reads SQL Server's processor, memory, files and counters", func() {
		pool, mock := mockDB(sqlmock.QueryMatcherRegexp)
		expectSQLServer(mock, nil)
		got, err := ReadMetrics(context.Background(), pool, EngineSQLServer)
		Expect(err).NotTo(HaveOccurred())
		Expect(got.Server.Gauges).To(Equal(map[string]float64{
			"cpu.percent": 30, "cpu.other": 10, "memory.used": 2048 * 1024, "memory.percent": 75, "connections": 12,
		}))
		Expect(got.Server.Counters).To(Equal(map[string]float64{"batches": 900}))
		Expect(got.Databases["orders"].Counters).To(HaveKeyWithValue("io.writeBytes", 2000.0))
	})

	It("claims nothing of other processes where the machine's idle time is unknown", func() {
		pool, mock := mockDB(sqlmock.QueryMatcherRegexp)
		mock.ExpectQuery(`dm_os_ring_buffers`).WillReturnRows(sqlmock.NewRows([]string{"sql", "idle"}).AddRow(5, 0))
		metrics := Metrics{Server: newReading()}
		Expect(readSQLServerCPU(context.Background(), pool, &metrics)).To(Succeed())
		Expect(metrics.Server.Gauges).To(Equal(map[string]float64{"cpu.percent": 5}))
	})

	It("names a group the login may not read and keeps the others", func() {
		pool, mock := mockDB(sqlmock.QueryMatcherRegexp)
		expectSQLServer(mock, errors.New("permission denied"))
		got, err := ReadMetrics(context.Background(), pool, EngineSQLServer)
		Expect(err).NotTo(HaveOccurred())
		Expect(got.Unavailable).To(ConsistOf(ContainSubstring("memory: permission denied")))
		Expect(got.Server.Gauges).To(HaveKey("cpu.percent"))
		Expect(got.Server.Gauges).NotTo(HaveKey("memory.percent"))
	})

	It("fails when no group can be read", func() {
		pool, mock := mockDB(sqlmock.QueryMatcherRegexp)
		mock.ExpectQuery(`FROM pg_stat_database`).WillReturnError(errors.New("gone"))
		_, err := ReadMetrics(context.Background(), pool, EnginePostgres)
		Expect(err).To(MatchError(ContainSubstring("gone")))
	})
})

var _ = Describe("rates between two readings", func() {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	reading := func(counters map[string]float64) Reading {
		return Reading{Gauges: map[string]float64{"connections": 3}, Counters: counters}
	}

	It("turns counters into per-second rates and derives latency and cache hits", func() {
		before := reading(map[string]float64{"io.reads": 10, "io.readStall": 100, "blocks.read": 0, "blocks.hit": 0})
		after := reading(map[string]float64{"io.reads": 30, "io.readStall": 200, "blocks.read": 25, "blocks.hit": 75})
		Expect(after.Since(before, 10*time.Second)).To(Equal(map[string]float64{
			"connections": 3, "io.reads": 2, "io.readLatency": 5, "cache.hit": 75,
		}))
	})

	It("adds the databases up, whatever was dropped or created in between", func() {
		metrics := func(databases map[string]float64) Metrics {
			all := Metrics{Server: reading(map[string]float64{"batches": 1}), Databases: map[string]Reading{}}
			for name, transactions := range databases {
				all.Databases[name] = Reading{Counters: map[string]float64{"transactions": transactions}}
			}
			return all
		}
		got := metrics(map[string]float64{"orders": 30, "created": 500}).Since(metrics(map[string]float64{"orders": 10, "dropped": 9000}), 10*time.Second)
		Expect(got[""]).To(Equal(map[string]float64{"connections": 3, "batches": 0, "transactions": 2}))
		Expect(got["orders"]).To(Equal(map[string]float64{"transactions": 2}))
	})

	It("has only gauges on the first reading and leaves out a counter that was reset", func() {
		first := reading(map[string]float64{"batches": 100})
		Expect(first.Since(Reading{}, 0)).To(Equal(map[string]float64{"connections": 3}))
		Expect(reading(map[string]float64{"batches": 5}).Since(first, at.Sub(at.Add(-time.Second)))).To(Equal(map[string]float64{"connections": 3}))
	})
})
