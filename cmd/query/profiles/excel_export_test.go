package profiles

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/flanksource/commons-db/query"
	"github.com/xuri/excelize/v2"
)

// A download and a scheduled report are written by different callers, and both
// owe the reader real Excel dates.
func TestExcelExportsWriteRealDates(t *testing.T) {
	columns := []query.ColumnDef{
		{Name: "native", Label: "Native", Type: query.ColumnTypeDateTime},
		{Name: "text", Label: "Text", Type: query.ColumnTypeDateTime},
		{Name: "wait", Label: "Wait", Type: query.ColumnTypeDuration, Unit: "ms"},
	}
	rows := []query.Row{{
		"native": time.Date(2026, 12, 22, 19, 26, 27, 0, time.FixedZone("CET", 3600)),
		"text":   "2026-12-22T20:26:27+02:00",
		"wait":   1500 * time.Millisecond,
	}}
	download := get(newExecStreamTest(t, rows, columns), "/api/v1/profile/export?format=excel", "")
	if download.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", download.Code, download.Body.String())
	}
	report, err := (&query.Result{Rows: rows}).Render(columns, "excel")
	if err != nil {
		t.Fatal(err)
	}

	for name, workbook := range map[string]string{"download": download.Body.String(), "scheduled report": report} {
		file, err := excelize.OpenReader(strings.NewReader(workbook))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		defer file.Close()
		shown, err := file.GetRows("Sheet1")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if want := []string{"Native (UTC)", "Text (UTC)", "Wait (ms)"}; !slices.Equal(shown[0], want) {
			t.Errorf("%s: headers = %q, want %q", name, shown[0], want)
		}
		if want := []string{"12/22/26 18:26", "12/22/26 18:26", "1500"}; !slices.Equal(shown[1], want) {
			t.Errorf("%s: row = %q, want %q", name, shown[1], want)
		}
		raw, err := file.GetCellValue("Sheet1", "B2", excelize.Options{RawCellValue: true})
		if err != nil || !strings.HasPrefix(raw, "46378.768") {
			t.Errorf("%s: text time is stored as %q (%v), want an Excel date serial", name, raw, err)
		}
	}
}
