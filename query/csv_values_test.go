package query_test

import (
	"time"

	"github.com/flanksource/commons-db/query"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("CSV export values", func() {
	started := time.Date(2026, 12, 22, 18, 26, 27, 689_000_000, time.UTC)

	It("writes instants with their zone and durations as numbers the header gives a unit", func() {
		result := query.Result{Rows: []query.Row{{
			"started": started, "logged": "2026-12-22T18:26:27.689Z", "elapsed": 1374.099,
			"wait": 1500 * time.Millisecond, "id": float64(12), "delta": -1.5, "status": "ok",
		}}}
		csv, err := result.Render([]query.ColumnDef{
			{Name: "started", Label: "Time", Type: query.ColumnTypeDateTime},
			{Name: "logged", Label: "Logged", Type: query.ColumnTypeDateTime},
			{Name: "elapsed", Label: "Duration", Type: query.ColumnTypeDuration, Unit: "ms"},
			{Name: "wait", Label: "Wait", Type: query.ColumnTypeDuration, Unit: "s"},
			{Name: "id", Label: "ID", Type: query.ColumnTypeNumber},
			{Name: "delta", Label: "Delta", Type: query.ColumnTypeNumber},
			{Name: "status", Label: "Status", Type: query.ColumnTypeStatus},
		}, "csv")
		Expect(err).ToNot(HaveOccurred())
		Expect(csv).To(Equal("Time,Logged,Duration (ms),Wait (s),ID,Delta,Status\n" +
			"2026-12-22T18:26:27.689Z,2026-12-22T18:26:27.689Z,1374.099,1.5,12,-1.5,ok\n"))
	})
})
