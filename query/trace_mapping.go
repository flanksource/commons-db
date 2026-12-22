package query

import (
	"encoding/json"
	"fmt"
	"maps"

	"github.com/flanksource/clicky/api"
	"github.com/flanksource/commons-db/context"
)

func normalizeTraceRow(ctx context.Context, profile Profile, row Row) error {
	if profile.RenderMode() != RenderTraces && profile.Search == nil {
		return nil
	}
	if err := profile.Spans.Validate(); err != nil {
		return err
	}
	canonical, err := mappedSpanDocument(ctx, profile, row)
	if err != nil {
		return err
	}
	stored := storedStatus(profile, row)
	for key, value := range canonical.Row() {
		row[key] = value
	}
	row["_trace"] = canonical
	if stored != nil {
		row[storedStatusKey] = stored
	}
	return nil
}

// storedStatusKey holds a SQL span's status as its source stores it. A SQL
// filter compares that value, not the canonical one the row displays; other
// providers translate the canonical status themselves.
const storedStatusKey = "_stored_status"

// storedStatus is the value a filter on the status column compares, or nil when
// the canonical status serves: the field a span mapping reads it from, as
// translateColumnTarget resolves the filter, else the status the row selected.
func storedStatus(profile Profile, row Row) any {
	if !supportsSQLIdentifiers(profile.Provider.Type) {
		return nil
	}
	source := "status"
	if mapping, ok := profile.Spans["status"]; ok {
		if mapping.CEL != "" || mapping.JSONPath != "" {
			return nil
		}
		source = mapping.Source
	}
	for _, column := range profile.Columns {
		if column.Name == "status" && column.Source != "" && column.Source != source {
			return nil
		}
	}
	value, _ := lookupRowPath(row, source)
	return value
}

func withStoredStatusFilters(rows []Row) []Row {
	out := make([]Row, len(rows))
	for index, row := range rows {
		out[index] = row
		if stored, ok := row[storedStatusKey]; ok {
			out[index] = maps.Clone(row)
			out[index]["status"] = api.TableCell{Value: row["status"], FilterValue: stored}
		}
	}
	return out
}

type MappingPreview struct {
	NormalizedRows   []Row           `json:"normalizedRows"`
	AvailableColumns []ColumnDef     `json:"availableColumns"`
	Rows             []Row           `json:"rows"`
	ResultColumns    []ResultColumn  `json:"resultColumns"`
	Document         json.RawMessage `json:"document"`
	// UnresolvedColumns are the declared columns no mapped row has a value for.
	UnresolvedColumns []UnresolvedColumn `json:"unresolvedColumns,omitempty"`
}

// PreviewMapping evaluates an authoring draft against retained sample input without querying a provider.
func PreviewMapping(ctx context.Context, profile Profile, rows []Row) (*MappingPreview, error) {
	if len(rows) > DefaultMaxPageSize {
		return nil, fmt.Errorf("mapping preview exceeds %d rows", DefaultMaxPageSize)
	}
	input, err := copyMappingRows(rows)
	if err != nil {
		return nil, err
	}
	normalized, err := copyMappingRows(input)
	if err != nil {
		return nil, err
	}
	for index, row := range normalized {
		if err := normalizeTraceRow(ctx, profile, row); err != nil {
			return nil, fmt.Errorf("row %d: %w", index+1, err)
		}
	}
	mapped, _, err := applyRowTransforms(ctx, profile, input)
	if err != nil {
		return nil, err
	}
	columns, err := DescribeResultColumns(ResultColumnOptions{Profile: profile})
	if err != nil {
		return nil, err
	}
	document, err := RenderClickyPage(profile, mapped)
	if err != nil {
		return nil, err
	}
	return &MappingPreview{
		NormalizedRows: normalized, AvailableColumns: SpanColumns(normalized), Rows: mapped, ResultColumns: columns,
		Document: json.RawMessage(document), UnresolvedColumns: unresolvedColumns(profile, mapped),
	}, nil
}
