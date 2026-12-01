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
// reopened with OpenOptions.RecordedKinds — gains every column of columns it
// lacks, added to its table in place with the rows already recorded reading
// null there, and its profiles are rebuilt to serve them. A column it holds
// with another type is refused, as is a kind a result type declared.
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
	added, retyped := newColumns(existing.registration.columns, columns)
	if len(retyped) > 0 {
		return fmt.Errorf("record kind %q is recorded with other types for %s: record the rows under another kind, or into another store",
			kind, strings.Join(retyped, ", "))
	}
	if len(added) == 0 {
		return nil
	}
	if err := r.schemas.AddColumns(kind, added); err != nil {
		return fmt.Errorf("record kind %q: %w", kind, err)
	}
	registration := *existing.registration
	registration.columns = append(slices.Clone(registration.columns), added...)
	return r.rebuildRecorded(existing, registration)
}

// PresentKind serves a recorded kind's profiles with the presentation of
// columns (PresentedColumns), matched by name onto the columns it records: the
// labels, formats and filter controls of the profile whose rows a sink
// recorded. A sink presents its profile's columns as it opens; a store
// reopened in another process knows only its catalog's names and types, so
// whoever holds the recording profile's columns presents them again. A column
// the kind does not record, a kind no sink recorded and a kind a result type
// declares are refused.
func (r *Registry) PresentKind(ctx context.Context, kind string, columns []query.ColumnDef) error {
	if r.catalogKinds && !r.IsVirtual(r.prefix+"/"+kind) {
		if err := r.recordCatalogKinds(ctx); err != nil {
			return err
		}
	}
	r.recordMu.Lock()
	defer r.recordMu.Unlock()
	name := r.prefix + "/" + kind
	r.mu.RLock()
	result, ok := r.results[name]
	r.mu.RUnlock()
	switch {
	case !ok:
		return fmt.Errorf("record kind %q is not recorded in this store", kind)
	case result.registration == nil || !result.registration.recorded:
		return fmt.Errorf("record kind %q: a result type declares it, so its profile presents its own columns", kind)
	}
	registration := *result.registration
	registration.columns = slices.Clone(registration.columns)
	var missing []string
	for _, presented := range PresentedColumns(columns) {
		index := slices.IndexFunc(registration.columns, func(held query.ColumnDef) bool { return held.Name == presented.Name })
		if index < 0 {
			missing = append(missing, presented.Name)
			continue
		}
		presented.Type = registration.columns[index].Type
		registration.columns[index] = presented
	}
	if len(missing) > 0 {
		return fmt.Errorf("record kind %q records no column %s to present", kind, strings.Join(missing, ", "))
	}
	return r.rebuildRecorded(result, registration)
}

// rebuildRecorded rebuilds a recorded kind's profile and streams profile over
// registration, replacing the ones it served.
func (r *Registry) rebuildRecorded(result registeredResult, registration registration) error {
	table, err := r.index.Table(result.Kind)
	if err != nil {
		return err
	}
	profile, err := r.resultProfile(table, registration)
	if err != nil {
		return fmt.Errorf("record kind %q: %w", result.Kind, err)
	}
	streams, err := r.streamsProfile(table, registration, profile)
	if err != nil {
		return fmt.Errorf("record kind %q: %w", result.Kind, err)
	}
	result.profile, result.registration, result.tableColumns = profile, &registration, len(table.Columns)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.results[result.Profile] = result
	r.results[streams.Name] = registeredResult{RegisteredResultType: result.RegisteredResultType, profile: streams, streams: true}
	return nil
}

// newColumns are the columns of wanted that have does not hold by name, and,
// as name:type, those it holds with another type.
func newColumns(have, wanted []query.ColumnDef) (added []query.ColumnDef, retyped []string) {
	for _, column := range wanted {
		index := slices.IndexFunc(have, func(held query.ColumnDef) bool { return held.Name == column.Name })
		switch {
		case index < 0:
			added = append(added, column)
		case have[index].Type != column.Type:
			retyped = append(retyped, column.Name+":"+string(column.Type))
		}
	}
	return added, retyped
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
