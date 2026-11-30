package query

// unresolvedColumns names the declared columns that no mapped sample row has a
// value for. It is a warning for the author, never a refusal: a source field
// can be absent from a sample because the data has not reached it yet, and an
// empty sample says nothing about any column.
func unresolvedColumns(columns []ColumnDef, rows []Row) []string {
	if len(rows) == 0 {
		return nil
	}
	var unresolved []string
	for _, column := range columns {
		resolved := false
		for _, row := range rows {
			if row[column.Name] != nil {
				resolved = true
				break
			}
		}
		if !resolved {
			unresolved = append(unresolved, column.Name)
		}
	}
	return unresolved
}
