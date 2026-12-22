package query

import (
	"encoding/json"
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

// CSVRow is row with the cells of columns, as declared before CSVColumns, in
// machine-readable form: instants in RFC 3339 with their zone, durations as a
// number in the unit the header names. Other values are left as they are.
func CSVRow(columns []api.ColumnDef, row Row) Row {
	out := make(Row, len(row))
	for name, value := range row {
		out[name] = value
	}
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
