package profiles

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/flanksource/clicky/formatters"
	"github.com/flanksource/commons-db/query"
)

type costShape struct {
	name    string
	columns int
	text    int
}

func (s costShape) profileColumns() []query.ColumnDef {
	columns := make([]query.ColumnDef, s.columns)
	for index := range columns {
		columns[index] = query.ColumnDef{Name: fmt.Sprintf("column_%d", index)}
	}
	return columns
}

func (s costShape) row(number int) query.Row {
	row := make(query.Row, s.columns)
	for index := range s.columns {
		name := "column_" + strconv.Itoa(index)
		switch index % 4 {
		case 0:
			row[name] = int64(number)*1000 + int64(index)
		case 1:
			row[name] = time.Unix(int64(number), 0).UTC()
		default:
			start := (number*31 + index*97) % (len(costText) - s.text)
			row[name] = strings.Clone(costText[start : start+s.text])
		}
	}
	return row
}

// costText does not compress to nothing, which a workbook's memory depends on.
var costText = func() string {
	random := rand.New(rand.NewPCG(1, 2))
	text := make([]byte, 1<<20)
	for index := range text {
		text[index] = "abcdefghijklmnopqrstuvwxyz ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"[random.IntN(63)]
	}
	return string(text)
}()

type countingWriter struct{ bytes int64 }

func (w *countingWriter) Write(p []byte) (int, error) {
	w.bytes += int64(len(p))
	return len(p), nil
}

func liveHeap() uint64 {
	sample := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	metrics.Read(sample)
	return sample[0].Value.Uint64()
}

func processCPU() time.Duration {
	var usage syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &usage)
	return time.Duration(usage.Utime.Nano() + usage.Stime.Nano())
}

// childMemory is what the processes under pid hold, which is where a PDF's
// memory goes.
func childMemory(pid int) uint64 {
	out, err := exec.Command("ps", "-axo", "pid=,ppid=,rss=").Output()
	if err != nil {
		return 0
	}
	parents, sizes := map[int]int{}, map[int]uint64{}
	for line := range strings.Lines(string(out)) {
		var child, parent int
		var size uint64
		if _, err := fmt.Sscan(line, &child, &parent, &size); err == nil {
			parents[child], sizes[child] = parent, size<<10
		}
	}
	var total uint64
	for child := range sizes {
		for at := parents[child]; at > 1; at = parents[at] {
			if at == pid {
				total += sizes[child]
				break
			}
		}
	}
	return total
}

// exportMeasure is one export's cost, with its rows made as they are read, so
// the memory is the format's own.
type exportMeasure struct {
	Format  string  `json:"format"`
	Shape   string  `json:"shape"`
	Rows    int     `json:"rows"`
	Cells   int     `json:"cells"`
	Bytes   int64   `json:"bytes"`
	HeapMB  float64 `json:"heapMB"`
	ChildMB float64 `json:"childMB"`
	CPU     float64 `json:"cpuSeconds"`
	Wall    float64 `json:"wallSeconds"`
	OutMB   float64 `json:"outMB"`
}

// TestMeasureExportCost records what each format costs, for exportCosts. It
// takes minutes, so it runs only when EXPORT_COST_OUT names the file to write.
func TestMeasureExportCost(t *testing.T) {
	out := os.Getenv("EXPORT_COST_OUT")
	if out == "" {
		t.Skip("set EXPORT_COST_OUT to measure what each export format costs")
	}
	file, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	encoder := json.NewEncoder(file)
	registerExportFormats()
	for _, format := range append(slices.Clone(RowsFormats), "pdf") {
		for _, shape := range []costShape{{"narrow", 4, 8}, {"wide", 40, 8}, {"text", 4, 1000}} {
			sizes := []int{5_000, 20_000}
			switch format {
			case "pdf":
				sizes = []int{250, 1_000}
			case "excel":
				sizes = []int{5_000, 20_000, 80_000}
			}
			for _, count := range sizes {
				measured, err := measureExport(format, shape, count)
				if err != nil {
					t.Errorf("%s/%s/%d: %v", format, shape.name, count, err)
					continue
				}
				if err := encoder.Encode(measured); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}

func measureExport(format string, shape costShape, count int) (exportMeasure, error) {
	defer debug.SetGCPercent(debug.SetGCPercent(5))
	columns, err := query.ClickyColumns(query.Profile{Name: "cost", Columns: shape.profileColumns()})
	if err != nil {
		return exportMeasure{}, err
	}
	rows := func(yield func(query.Row, error) bool) {
		for number := range count {
			if !yield(shape.row(number), nil) {
				return
			}
		}
	}
	runtime.GC()
	base, cpu, started := liveHeap(), processCPU(), time.Now()
	stop, sampled := make(chan struct{}), make(chan [2]uint64)
	go func() {
		var heap, children uint64
		for {
			heap = max(heap, liveHeap())
			if format == "pdf" {
				children = max(children, childMemory(syscall.Getpid()))
			}
			select {
			case <-stop:
				sampled <- [2]uint64{heap, children}
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
	out := &countingWriter{}
	_, err = formatters.WriteTableStream(context.Background(), out, newProfileClickyRows(rows, columns, 0),
		formatters.StreamOptions{Format: format, MaxRows: int64(count)})
	close(stop)
	peak := <-sampled
	const mb = 1 << 20
	return exportMeasure{
		Format: format, Shape: shape.name, Rows: count, Cells: count * shape.columns,
		Bytes:  int64(count) * int64(shape.columns) / 2 * int64(shape.text),
		HeapMB: float64(peak[0]-min(base, peak[0])) / mb, ChildMB: float64(peak[1]) / mb,
		CPU: (processCPU() - cpu).Seconds(), Wall: time.Since(started).Seconds(), OutMB: float64(out.bytes) / mb,
	}, err
}
