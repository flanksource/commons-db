package query

import (
	"encoding/json"
	"maps"
	"strconv"
	"time"

	"github.com/flanksource/clicky/api"
)

// CSVColumns are columns as a CSV export heads them. A CSV is read by programs,
// so its cells carry values rather than display text: the display format and
// unit are dropped, and a unit the reader still needs moves into the header.
// CSVRow writes the matching cells.
func CSVColumns(columns []api.ColumnDef) []api.ColumnDef {
	out := make([]api.ColumnDef, len(columns))
	for index, column := range columns {
		if unit := csvUnit(column); unit != "" {
			label := column.Label
			if label == "" {
				label = column.Name
			}
			column.Label = label + " (" + unit + ")"
		}
		if !api.IsStructuredColumnType(column.Type) {
			column.Format, column.Unit = "", ""
		}
		out[index] = column
	}
	return out
}

// ExcelColumns are columns as an Excel export heads them: a unit moves into the
// header as in a CSV, and so does the zone, which an Excel date cannot hold.
// ExcelRow writes the matching cells.
func ExcelColumns(columns []api.ColumnDef) []api.ColumnDef {
	out := CSVColumns(columns)
	for index, column := range columns {
		if column.Format == api.FormatDate {
			out[index].Label = out[index].DisplayLabel() + " (UTC)"
		}
	}
	return out
}

// ExcelRow is row with the cells of columns, as declared before ExcelColumns,
// in the types a sheet calculates with: every time a date in UTC, whether its
// source returned a time or text, and durations a number in the unit the header
// names. Text in a time column that is no time is left as it is.
func ExcelRow(columns []api.ColumnDef, row Row) Row {
	out := maps.Clone(row)
	for _, column := range columns {
		switch typed := row[column.Name].(type) {
		case time.Time:
			out[column.Name] = excelInstant(typed)
		case *time.Time:
			out[column.Name] = nil
			if typed != nil {
				out[column.Name] = excelInstant(*typed)
			}
		case string:
			if column.Format != api.FormatDate {
				continue
			}
			for _, layout := range textInstantLayouts {
				if parsed, err := time.Parse(layout, typed); err == nil {
					out[column.Name] = excelInstant(parsed)
					break
				}
			}
		case time.Duration:
			if scale, ok := csvDurationScale[csvUnit(column)]; ok {
				out[column.Name] = float64(typed) / scale
			}
		}
	}
	return out
}

// textInstantLayouts are the forms a source writes a time in as text. One with
// no zone is read as UTC, as database drivers read a column that has none.
var textInstantLayouts = []string{
	time.RFC3339Nano, "2006-01-02 15:04:05.999999999Z07:00", "2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05.999999999", time.DateOnly,
}

func excelInstant(value time.Time) any {
	if value.IsZero() {
		return nil
	}
	return value.UTC()
}

// CSVRow is row with the cells of columns, as declared before CSVColumns, in
// machine-readable form: instants in RFC 3339 with their zone, durations as a
// number in the unit the header names. Other values are left as they are.
func CSVRow(columns []api.ColumnDef, row Row) Row {
	out := maps.Clone(row)
	for _, column := range columns {
		value, exists := row[column.Name]
		if !exists {
			continue
		}
		switch typed := value.(type) {
		case time.Time:
			out[column.Name] = csvInstant(typed)
		case *time.Time:
			if typed == nil {
				out[column.Name] = nil
			} else {
				out[column.Name] = csvInstant(*typed)
			}
		case time.Duration:
			if scale, ok := csvDurationScale[csvUnit(column)]; ok {
				out[column.Name] = csvNumber(float64(typed) / scale)
			}
		case float64:
			out[column.Name] = csvNumber(typed)
		}
	}
	return out
}

// csvNumber is value written out in full. A json.Number stays a number to the
// writer, which quotes a string starting with "-" as a possible formula.
func csvNumber(value float64) json.Number {
	return json.Number(strconv.FormatFloat(value, 'f', -1, 64))
}

func csvInstant(value time.Time) any {
	if value.IsZero() {
		return nil
	}
	return value.Format(time.RFC3339Nano)
}

var csvDurationScale = map[string]float64{
	api.ColumnUnitNanoseconds:  float64(time.Nanosecond),
	api.ColumnUnitMicroseconds: float64(time.Microsecond),
	api.ColumnUnitMilliseconds: float64(time.Millisecond),
	api.ColumnUnitSeconds:      float64(time.Second),
}

// csvUnit is the unit a column's bare numbers are in, "" for one whose number
// needs none. A duration that declares no unit is in milliseconds, as it is
// when it is filtered.
func csvUnit(column api.ColumnDef) string {
	switch column.Unit {
	case api.ColumnUnitNone, api.ColumnUnitShort:
		return ""
	case "":
		if column.Format == api.FieldTypeDuration {
			return api.ColumnUnitMilliseconds
		}
		return ""
	case api.ColumnUnitPercentUnit:
		return "ratio"
	case api.ColumnUnitDecimalBytes:
		return api.ColumnUnitBytes
	default:
		return column.Unit
	}
}
