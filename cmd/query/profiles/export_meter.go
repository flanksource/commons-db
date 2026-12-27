package profiles

import (
	"math"
	"time"

	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons/properties"
)

const (
	// PropertyExportMemory is how much memory one export may use, such as 512MB,
	// in place of a share of what is free when it starts.
	PropertyExportMemory = "export.memory"
	// PropertyExportCPU is how long one export may spend writing its rows.
	PropertyExportCPU = "export.cpu"

	defaultExportCPU = time.Minute
	// exportMemoryShare leaves room for the exports and queries beside this one.
	exportMemoryShare = 4
	// minExportMemory keeps small exports working on a machine with little free.
	minExportMemory = 128 << 20
	// maxStreamedRows bounds the formats that cost no memory, for the source's sake.
	maxStreamedRows = 1_000_000
	// maxSheetRows is a worksheet's 1,048,576 less its header.
	maxSheetRows = 1_048_575
	// heapGrowth is the heap Go grows to, over what is live, before collecting.
	heapGrowth = 2
)

// rowCost is what a row adds: for each of its cells, and for each byte of text
// in them.
type rowCost struct {
	cellMemory, byteMemory float64
	// Nanoseconds.
	cellTime, byteTime float64
}

// exportCosts are measured by TestMeasureExportCost, whose results they round
// up: run it again when clicky's writers change. A format that writes each row
// as it arrives holds none. A PDF's memory is Chromium's, over the 1.2 GB it
// starts with whatever it prints, and its time is the wall's.
var exportCosts = map[string]rowCost{
	"csv":      {cellTime: 5_000, byteTime: 25},
	"json":     {cellTime: 3_000, byteTime: 17},
	"ndjson":   {cellTime: 2_600, byteTime: 9},
	"yaml":     {cellTime: 21_000, byteTime: 112},
	"markdown": {cellTime: 4_200, byteTime: 22},
	"html":     {cellTime: 3_800, byteTime: 16},
	"excel":    {cellMemory: 20 * heapGrowth, byteMemory: 2 * heapGrowth, cellTime: 5_000, byteTime: 20},
	"pdf":      {cellMemory: 64 << 10, byteMemory: 450, cellTime: 230_000, byteTime: 2_400},
}

type exportBudget struct {
	memory float64
	cpu    time.Duration
}

func currentExportBudget() exportBudget {
	budget := exportBudget{cpu: properties.Duration(defaultExportCPU, PropertyExportCPU)}
	if memory := properties.Bytes(0, PropertyExportMemory); memory > 0 {
		budget.memory = float64(memory)
		return budget
	}
	budget.memory = max(minExportMemory, float64(availableMemory())/exportMemoryShare)
	return budget
}

// ExportMeter says how many rows an export has room for. It charges each row
// what its format was measured to cost, so wide rows and long text end an
// export sooner than narrow ones.
type ExportMeter struct {
	cost    rowCost
	budget  exportBudget
	maxRows int

	rows        int
	memory, cpu float64
}

func newExportMeter(format string, budget exportBudget) *ExportMeter {
	meter := &ExportMeter{cost: exportCosts[format], budget: budget, maxRows: maxStreamedRows}
	switch format {
	case "excel":
		meter.maxRows = maxSheetRows
	case "pdf":
		meter.maxRows = maxPDFRows
	}
	return meter
}

// NewExportMeter meters an export of format against what is free now.
func NewExportMeter(format string) *ExportMeter {
	return newExportMeter(format, currentExportBudget())
}

// MaxRows is the most the format takes, however small its rows.
func (m *ExportMeter) MaxRows() int { return m.maxRows }

// Fits charges row, and reports whether there was room for it. The first row
// always fits.
func (m *ExportMeter) Fits(row query.Row) bool {
	cells, text := rowSize(row)
	memory := m.memory + m.cost.cellMemory*cells + m.cost.byteMemory*text
	cpu := m.cpu + m.cost.cellTime*cells + m.cost.byteTime*text
	if m.rows > 0 && (m.rows >= m.maxRows || memory > m.budget.memory || cpu > float64(m.budget.cpu)) {
		return false
	}
	m.rows, m.memory, m.cpu = m.rows+1, memory, cpu
	return true
}

// Estimate is how many rows like those charged so far fit in all.
func (m *ExportMeter) Estimate() int {
	if m.rows == 0 {
		return m.maxRows
	}
	used := max(m.memory/m.budget.memory, m.cpu/float64(m.budget.cpu))
	if used*float64(m.maxRows) <= float64(m.rows) {
		return m.maxRows
	}
	return max(m.rows, int(float64(m.rows)/used))
}

// estimateFrom is Estimate for rows like sample, charging this meter nothing.
func (m *ExportMeter) estimateFrom(sample []query.Row) int {
	probe := *m
	for _, row := range sample {
		if !probe.Fits(row) {
			break
		}
	}
	return probe.Estimate()
}

const typicalCellText = 24

// estimateExportRows is about how many rows of columns cells a format takes
// now, to two figures, for a reader choosing one before any row is read.
func estimateExportRows(format string, columns int) int {
	meter := newExportMeter(format, currentExportBudget())
	cells := float64(columns)
	meter.rows = 1
	meter.memory = cells * (meter.cost.cellMemory + typicalCellText*meter.cost.byteMemory)
	meter.cpu = cells * (meter.cost.cellTime + typicalCellText*meter.cost.byteTime)
	return meter.roughly(meter.Estimate())
}

// EstimateExports is about how many rows like sample each format takes now.
func EstimateExports(sample []query.Row) map[string]int {
	budget := currentExportBudget()
	limits := make(map[string]int, len(RowsFormats))
	for _, format := range RowsFormats {
		meter := newExportMeter(format, budget)
		limits[format] = meter.roughly(meter.estimateFrom(sample))
	}
	return limits
}

// roughly is estimate to two figures, unless it is the format's own ceiling.
func (m *ExportMeter) roughly(estimate int) int {
	if estimate == m.maxRows || estimate < 100 {
		return estimate
	}
	figure := int(math.Pow10(int(math.Log10(float64(estimate))) - 1))
	return estimate / figure * figure
}

// rowSize counts the cells of a row, those nested in its values included, and
// the bytes of text in them.
func rowSize(value any) (cells, text float64) {
	switch typed := value.(type) {
	case string:
		return 1, float64(len(typed))
	case []byte:
		return 1, float64(len(typed))
	case map[string]any:
		for _, item := range typed {
			itemCells, itemText := rowSize(item)
			cells, text = cells+itemCells, text+itemText
		}
		return cells, text
	case []any:
		for _, item := range typed {
			itemCells, itemText := rowSize(item)
			cells, text = cells+itemCells, text+itemText
		}
		return cells, text
	default:
		return 1, 0
	}
}
