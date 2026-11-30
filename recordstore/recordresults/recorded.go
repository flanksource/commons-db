// Recorded kinds: the dynamic kinds a RecordSink declares from a profile's
// columns, served like any result type as <prefix>/<kind>.
package recordresults

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/recordstore"
)

// RecordKind declares kind dynamic with columns and serves its streams as the
// result profile <prefix>/<kind> (and <prefix>/<kind>/streams), titled by the
// kind. A kind already recorded — by an earlier RecordKind, or by a store
// reopened with OpenOptions.RecordedKinds — whose columns include every one of
// columns, by name and type, is left as it is: its table already holds them.
// One that lacks any is refused, as is a kind a result type declared.
func (r *Registry) RecordKind(kind string, columns []query.ColumnDef) error {
	r.recordMu.Lock()
	defer r.recordMu.Unlock()
	profile := r.prefix + "/" + kind
	r.mu.RLock()
	existing, recorded := r.results[profile]
	r.mu.RUnlock()
	if !recorded {
		return r.register(registration{
			result:  RegisteredResultType{Kind: kind, Title: kind, Profile: profile},
			columns: columns, options: recordstore.KindOptions{Dynamic: true}, recorded: true,
		})
	}
	if existing.registration == nil || !existing.registration.recorded {
		return fmt.Errorf("record kind %q: a result type declares it; record the rows under another kind", kind)
	}
	if missing := missingColumns(existing.registration.columns, columns); len(missing) > 0 {
		return fmt.Errorf("record kind %q is recorded with other columns than %s: record the rows under another kind, or into another store",
			kind, strings.Join(missing, ", "))
	}
	return nil
}

// missingColumns are the columns of wanted that have does not hold with the
// same type, as name:type.
func missingColumns(have, wanted []query.ColumnDef) []string {
	var missing []string
	for _, column := range wanted {
		if !slices.ContainsFunc(have, func(held query.ColumnDef) bool { return held.Name == column.Name && held.Type == column.Type }) {
			missing = append(missing, column.Name+":"+string(column.Type))
		}
	}
	return missing
}

// recordCatalogKinds declares every kind the index's catalog records that the
// registry does not serve yet, as the dynamic kind a RecordSink recorded, with
// every column its table holds. A typed kind no Register declared is refused:
// only its result type can read it as written.
func (r *Registry) recordCatalogKinds(ctx context.Context) error {
	kinds, err := r.index.CatalogKinds(ctx)
	if err != nil {
		return err
	}
	for _, kind := range kinds {
		if r.IsVirtual(r.prefix + "/" + kind.Kind) {
			continue
		}
		if kind.Typed {
			return fmt.Errorf("kind %q in %s keys, compresses or indexes its rows, which no RecordSink records: register its result type", kind.Kind, r.index.Path())
		}
		if err := r.RecordKind(kind.Kind, kind.Columns); err != nil {
			return err
		}
	}
	return nil
}
