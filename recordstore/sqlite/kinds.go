package sqlite

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/flanksource/commons-db/query"
)

// CatalogKind is one kind as the file's catalog records it: every column its
// table holds beyond the store's own, each with the type it was stored as.
// Typed reports what only a declared result type gives a kind — a key, a
// compressed column or an index — so the kind cannot be read back as the
// plain dynamic kind a row sink records.
type CatalogKind struct {
	Kind    string
	Columns []query.ColumnDef
	Typed   bool
}

// CatalogKinds lists every kind the file's catalog records, by kind. It reads
// the catalog alone, so it lists kinds no schema of this process declares.
func (b *Backend) CatalogKinds(ctx context.Context) ([]CatalogKind, error) {
	rows, err := b.database.Reader().QueryContext(ctx, `SELECT kind, columns, indexes FROM record_kinds ORDER BY kind`)
	if err != nil {
		return nil, fmt.Errorf("sqlite record store %s: list kinds: %w", b.Path(), err)
	}
	defer func() { _ = rows.Close() }()
	var kinds []CatalogKind
	for rows.Next() {
		var kind, columns, indexes string
		if err := rows.Scan(&kind, &columns, &indexes); err != nil {
			return nil, err
		}
		entry, err := catalogKind(kind, columns, indexes)
		if err != nil {
			return nil, fmt.Errorf("sqlite record store %s: %w", b.Path(), err)
		}
		kinds = append(kinds, entry)
	}
	return kinds, rows.Err()
}

// catalogKind reads one record_kinds entry: its column entries, then the key
// and conflict entries a keyed kind adds, which mark it typed.
func catalogKind(kind, columns, indexes string) (CatalogKind, error) {
	var parts []string
	if err := json.Unmarshal([]byte(columns), &parts); err != nil {
		return CatalogKind{}, fmt.Errorf("kind %q: decode catalog columns: %w", kind, err)
	}
	stored, err := decodeIndexes(indexes)
	if err != nil {
		return CatalogKind{}, fmt.Errorf("kind %q: %w", kind, err)
	}
	entry := CatalogKind{Kind: kind, Typed: len(stored) > 0}
	for _, part := range parts {
		column, ok := parseStoredColumn(part)
		switch {
		case !ok:
			entry.Typed = true
		case column.declared == streamColumn || column.declared == seqColumn:
		default:
			entry.Typed = entry.Typed || column.compressed()
			entry.Columns = append(entry.Columns, column.def())
		}
	}
	return entry, nil
}
