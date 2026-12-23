package query

import (
	"bytes"
	stdcontext "context"
	"fmt"
	"sort"

	"github.com/flanksource/clicky"
	"github.com/flanksource/clicky/api"
	"github.com/flanksource/clicky/formatters"
)

// rowProvider adapts a single Row plus a shared column schema to clicky's
// api.TableProvider so the Result can be rendered through every clicky
// formatter (table, csv, json, xlsx, html-react, ...).
type rowProvider struct {
	cols   []api.ColumnDef
	row    Row
	detail api.Textable
}

func (r rowProvider) Columns() []api.ColumnDef { return r.cols }
func (r rowProvider) Row() map[string]any      { return r.row }
func (r rowProvider) RowDetail() api.Textable  { return r.detail }

type RowDetailPresenter interface {
	Detail(Row) (api.Textable, error)
}

// Table builds a clicky TextTable from the Result. When columns is empty, the
// columns are derived from the union of row keys (sorted for determinism).
func (r *Result) Table(columns []ColumnDef) api.TextTable {
	cols := clickyColumns(columns, r.Rows, r.ColumnFilterKeys, r.ColumnSortKeys)
	if len(r.Rows) == 0 {
		return api.NewEmptyTable(cols)
	}

	providers := make([]rowProvider, len(r.Rows))
	for i, row := range r.Rows {
		providers[i] = rowProvider{cols: cols, row: styledRow(row, r.styleFor(i))}
	}
	return api.NewTableFrom(providers)
}

// styleFor returns the cell styles for row index, or nil when the result
// carries none.
func (r *Result) styleFor(index int) map[string]string {
	if index >= len(r.Styles) {
		return nil
	}
	return r.Styles[index]
}

// styledRow wraps each styled cell as an api.Text so clicky renders the class
// with the value. The original row is left alone — it is the same map an export
// reads — and unstyled cells pass through untouched.
func styledRow(row Row, styles map[string]string) Row {
	if len(styles) == 0 {
		return row
	}
	out := make(Row, len(row))
	for name, value := range row {
		if class, ok := styles[name]; ok {
			out[name] = api.TableCell{Value: api.Text{}.Append(fmt.Sprint(value), class), FilterValue: value}
			continue
		}
		out[name] = value
	}
	return out
}

// Render formats the Result in the given clicky format (e.g. "table", "csv",
// "json", "xlsx", "html").
func (r *Result) Render(columns []ColumnDef, format string) (string, error) {
	for index, row := range r.Rows {
		if err := validateAcyclicValue(row); err != nil {
			return "", fmt.Errorf("row %d cannot be rendered: %w", index, err)
		}
	}
	if usesPresentation(format) && r.Presenter != nil {
		table, err := r.presentedTable(columns)
		if err != nil {
			return "", err
		}
		return clicky.Format(table, clicky.FormatOptions{Format: format})
	}
	if format == "csv" {
		return clicky.Format(r.csvTable(columns), clicky.FormatOptions{Format: format})
	}
	if format == "excel" || format == "xlsx" {
		return r.excel(columns)
	}
	return clicky.Format(r.Table(columns), clicky.FormatOptions{Format: format})
}

// excel renders through the writer a streamed download uses, so a scheduled
// report and a downloaded one hold the same cells.
func (r *Result) excel(columns []ColumnDef) (string, error) {
	declared := clickyColumns(columns, r.Rows, r.ColumnFilterKeys, r.ColumnSortKeys)
	rows := &excelRows{declared: declared, rows: r.Rows, index: -1}
	var output bytes.Buffer
	if _, err := formatters.WriteTableStream(stdcontext.Background(), &output, rows, formatters.StreamOptions{Format: "excel"}); err != nil {
		return "", err
	}
	return output.String(), nil
}

type excelRows struct {
	declared []api.ColumnDef
	rows     []Row
	index    int
}

func (r *excelRows) Columns() []api.ColumnDef { return ExcelColumns(r.declared) }
func (r *excelRows) Next() bool               { r.index++; return r.index < len(r.rows) }
func (r *excelRows) Row() map[string]any      { return ExcelRow(r.declared, r.rows[r.index]) }
func (r *excelRows) Err() error               { return nil }
func (r *excelRows) Close() error             { return nil }

func (r *Result) csvTable(columns []ColumnDef) api.TextTable {
	declared := clickyColumns(columns, r.Rows, r.ColumnFilterKeys, r.ColumnSortKeys)
	headed := CSVColumns(declared)
	if len(r.Rows) == 0 {
		return api.NewEmptyTable(headed)
	}
	providers := make([]rowProvider, len(r.Rows))
	for index, row := range r.Rows {
		providers[index] = rowProvider{cols: headed, row: CSVRow(declared, row)}
	}
	return api.NewTableFrom(providers)
}

func usesPresentation(format string) bool {
	switch format {
	case "clicky-json", "table", "pretty", "ansi", "html", "markdown", "pdf":
		return true
	default:
		return false
	}
}

func (r *Result) presentedTable(columns []ColumnDef) (api.TextTable, error) {
	cols := mergePresentedColumns(
		r.Presenter.Columns(),
		clickyColumns(columns, r.Rows, r.ColumnFilterKeys, r.ColumnSortKeys),
	)
	if len(r.Rows) == 0 {
		return api.NewEmptyTable(cols), nil
	}
	providers := make([]rowProvider, len(r.Rows))
	for index, raw := range r.Rows {
		row, err := r.Presenter.Present(raw)
		if err != nil {
			return api.TextTable{}, fmt.Errorf("present row %d: %w", index, err)
		}
		for name, value := range raw {
			if _, exists := row[name]; !exists {
				row[name] = value
			}
		}
		if err := validateAcyclicValue(row); err != nil {
			return api.TextTable{}, fmt.Errorf("presented row %d cannot be rendered: %w", index, err)
		}
		var detail api.Textable
		if presenter, ok := r.Presenter.(RowDetailPresenter); ok {
			detail, err = presenter.Detail(raw)
			if err != nil {
				return api.TextTable{}, fmt.Errorf("present row %d detail: %w", index, err)
			}
		}
		providers[index] = rowProvider{cols: cols, row: row, detail: detail}
	}
	return api.NewTableFrom(providers), nil
}

// DisplayTable restores typed rows and details for terminal and web table hosts.
func (r *Result) DisplayTable(columns []ColumnDef) (api.TextTable, error) {
	if r.Presenter == nil {
		return r.Table(columns), nil
	}
	return r.presentedTable(columns)
}

func mergePresentedColumns(presented, declared []api.ColumnDef) []api.ColumnDef {
	byName := make(map[string]api.ColumnDef, len(declared))
	for _, column := range declared {
		byName[column.Name] = column
	}
	out := make([]api.ColumnDef, len(presented))
	for index, column := range presented {
		declaredColumn, exists := byName[column.Name]
		if exists {
			if column.Label == "" {
				column.Label = declaredColumn.Label
			}
			if column.Kind == "" {
				column.Kind = declaredColumn.Kind
			}
			if column.Type == "" {
				column.Type = declaredColumn.Type
			}
			if column.Format == "" {
				column.Format = declaredColumn.Format
			}
			if column.Unit == "" {
				column.Unit = declaredColumn.Unit
			}
			column.FilterKey = declaredColumn.FilterKey
			column.SortKey = declaredColumn.SortKey
		}
		out[index] = column
		delete(byName, column.Name)
	}
	for _, column := range declared {
		if _, exists := byName[column.Name]; exists && !column.Hidden {
			column.DefaultHidden = true
			out = append(out, column)
		}
	}
	return out
}

// ClickyColumns maps a profile's declared columns to the shared Clicky contract.
func ClickyColumns(profile Profile) ([]api.ColumnDef, error) {
	keys, err := profile.ColumnFilterKeys()
	if err != nil {
		return nil, err
	}
	sortKeys, err := profile.ColumnSortKeys()
	if err != nil {
		return nil, err
	}
	return clickyColumns(profile.Columns, nil, keys, sortKeys), nil
}

// clickyColumns maps profile columns to clicky column definitions, deriving the
// schema from row keys when no columns are declared.
func clickyColumns(columns []ColumnDef, rows []Row, filterKeys, sortKeys map[string]string) []api.ColumnDef {
	if len(columns) == 0 {
		columns = deriveColumns(rows)
	}

	out := make([]api.ColumnDef, 0, len(columns))
	for _, c := range columns {
		// A hidden column rides along as row metadata and never reaches the
		// table's column list, so the kind that marks the trace id would go with
		// it. That column is listed instead, hidden until a viewer shows it.
		hidden := c.Hidden
		defaultHidden := hidden && c.Kind == ColumnKindTraceID
		if defaultHidden {
			hidden = false
		}
		out = append(out, api.ColumnDef{
			Name:          c.Name,
			Label:         c.Label,
			Kind:          string(c.Kind),
			Type:          string(c.Type),
			Format:        c.clickyFormat(),
			Unit:          c.Unit,
			MaxWidth:      c.Width,
			Hidden:        hidden,
			DefaultHidden: defaultHidden,
			FilterKey:     filterKeys[c.Name],
			SortKey:       sortKeys[c.Name],
		})
	}
	return out
}

// deriveColumns builds a stable, sorted column list from the union of row keys.
func deriveColumns(rows []Row) []ColumnDef {
	seen := map[string]bool{}
	var names []string
	for _, row := range rows {
		for k := range row {
			if !seen[k] {
				seen[k] = true
				names = append(names, k)
			}
		}
	}
	sort.Strings(names)

	cols := make([]ColumnDef, len(names))
	for i, n := range names {
		cols[i] = ColumnDef{Name: n}
	}
	return cols
}
