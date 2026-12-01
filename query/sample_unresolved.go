package query

// UnresolvedReason says why a declared column has no value in any sampled row,
// so the author is told what to fix rather than only which column is empty.
type UnresolvedReason string

const (
	// UnresolvedNoSource is a column that declares no source, jsonpath or cel
	// and is produced by no alias: it reads a field named after itself, and no
	// sampled row has one. A column just added in the editor is in this state
	// until a source is chosen.
	UnresolvedNoSource UnresolvedReason = "no_source"
	// UnresolvedNoValue is a column whose declared source, path or expression
	// yields nothing in every sampled row.
	UnresolvedNoValue UnresolvedReason = "no_value"
)

// UnresolvedColumn is a declared column no mapped sample row has a value for.
type UnresolvedColumn struct {
	Name   string           `json:"name"`
	Reason UnresolvedReason `json:"reason"`
}

// unresolvedColumns names the declared columns that no mapped sample row has a
// value for. It is a warning for the author, never a refusal: a source field
// can be absent from a sample because the data has not reached it yet, and an
// empty sample says nothing about any column.
func unresolvedColumns(profile Profile, rows []Row) []UnresolvedColumn {
	if len(rows) == 0 {
		return nil
	}
	aliased := map[string]bool{}
	for _, alias := range profile.Aliases {
		aliased[alias.Name] = true
	}
	var unresolved []UnresolvedColumn
	for _, column := range profile.Columns {
		if columnHasSampleValue(column.Name, rows) {
			continue
		}
		reason := UnresolvedNoValue
		if column.Source == "" && column.JSONPath == "" && column.CEL == "" && !aliased[column.Name] {
			reason = UnresolvedNoSource
		}
		unresolved = append(unresolved, UnresolvedColumn{Name: column.Name, Reason: reason})
	}
	return unresolved
}

func columnHasSampleValue(name string, rows []Row) bool {
	for _, row := range rows {
		if row[name] != nil {
			return true
		}
	}
	return false
}
