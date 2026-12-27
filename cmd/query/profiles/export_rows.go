package profiles

import (
	"context"
	"fmt"
	"io"
	"iter"
	"maps"
	"slices"

	"github.com/flanksource/clicky/formatters"
	"github.com/flanksource/commons-db/query"
)

// RowsFormats are the formats WriteRows writes.
var RowsFormats = []string{"csv", "excel", "json", "ndjson", "yaml", "markdown", "html"}

// flushRows is how often the rows written so far are sent on, so a slow
// source's file still arrives as it is read.
const flushRows = 500

// RowsExport is a result to be written as a file.
type RowsExport struct {
	Format string
	// Columns are the file's, in order.
	Columns []query.ColumnDef
	Rows    iter.Seq2[query.Row, error]
	// Meter ends the file where there is no more room for it; nil never does.
	Meter *ExportMeter
	Track *ExportTrack
}

// ColumnsOf are the columns of rows that no source described: every key they
// have, sorted.
func ColumnsOf(rows []query.Row) []query.ColumnDef {
	names := map[string]bool{}
	for _, row := range rows {
		for name := range row {
			names[name] = true
		}
	}
	columns := make([]query.ColumnDef, 0, len(names))
	for _, name := range slices.Sorted(maps.Keys(names)) {
		columns = append(columns, query.ColumnDef{Name: name})
	}
	return columns
}

func (e RowsExport) Validate() error {
	if !slices.Contains(RowsFormats, e.Format) {
		return fmt.Errorf("export format %q is none of %v", e.Format, RowsFormats)
	}
	return nil
}

func (e RowsExport) ContentType() string { return exportContentType(e.Format) }

// Filename is stem as a file of the export's format.
func (e RowsExport) Filename(stem string) string {
	return sanitizeExportFilename(stem + exportExtension(e.Format))
}

// WriteRows writes export as a profile's own export writes its rows, each as it
// arrives where the format allows it. It reports whether the meter ended it.
func WriteRows(ctx context.Context, w io.Writer, export RowsExport) (truncated bool, err error) {
	if err := export.Validate(); err != nil {
		return false, err
	}
	columns, err := query.ClickyColumns(query.Profile{Name: "export", Columns: export.Columns})
	if err != nil {
		return false, err
	}
	rows := export.Rows
	switch export.Format {
	case "csv":
		rows, columns = convertRows(columns, rows, query.CSVRow), query.CSVColumns(columns)
	case "excel":
		registerExportFormats()
		rows, columns = convertRows(columns, rows, query.ExcelRow), query.ExcelColumns(columns)
	}
	source := newProfileClickyRows(rows, columns, 0)
	source.meter, source.track = export.Meter, export.Track
	_, err = formatters.WriteTableStream(ctx, w, source, formatters.StreamOptions{Format: export.Format, FlushEvery: flushRows})
	return source.overflowed, err
}
