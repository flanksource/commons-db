package profiles

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/profilestore"
)

type ResolvedProfile struct {
	Profile           query.Profile
	ConnectionProfile string
}

func Resolve(ctx context.Context, store profilestore.Store, name string) (ResolvedProfile, error) {
	return resolve(ctx, store, name, nil)
}

func resolve(ctx context.Context, store profilestore.Store, name string, path []string) (ResolvedProfile, error) {
	if index := slices.Index(path, name); index >= 0 {
		return ResolvedProfile{}, fmt.Errorf("profile import cycle: %s", strings.Join(append(path[index:], name), " -> "))
	}
	current, err := store.Get(ctx, name)
	if err != nil {
		return ResolvedProfile{}, fmt.Errorf("resolve profile %q: %w", name, err)
	}
	if current.Name == "" {
		return ResolvedProfile{}, fmt.Errorf("resolve profile %q: profile not found", name)
	}
	virtual, readOnly, expiresAt := current.Virtual, current.ReadOnly, current.ExpiresAt

	var result ResolvedProfile
	for _, importedName := range current.Imports {
		imported, err := resolve(ctx, store, importedName, append(path, name))
		if err != nil {
			return ResolvedProfile{}, fmt.Errorf("profile %q imports %q: %w", current.Name, importedName, err)
		}
		previousType := result.Profile.Provider.Type
		previousConnection := result.Profile.Provider.Connection
		result.Profile = mergeProfile(result.Profile, imported.Profile)
		if imported.Profile.Provider.Type != "" &&
			(result.ConnectionProfile == "" || result.Profile.Provider.Type != previousType || result.Profile.Provider.Connection != previousConnection) {
			result.ConnectionProfile = imported.ConnectionProfile
		}
	}

	previousType := result.Profile.Provider.Type
	result.Profile = mergeProfile(result.Profile, current)
	result.Profile.Name = current.Name
	result.Profile.Virtual, result.Profile.ReadOnly, result.Profile.ExpiresAt = virtual, readOnly, expiresAt
	result.Profile.Imports = nil
	if current.Provider.Connection != "" || current.Provider.Type != "" && current.Provider.Type != previousType {
		result.ConnectionProfile = current.Name
	}
	if result.ConnectionProfile == "" && result.Profile.Provider.Type != "" {
		result.ConnectionProfile = current.Name
	}
	return result, nil
}

func mergeProfile(base, overlay query.Profile) query.Profile {
	merged := base
	if overlay.Name != "" {
		merged.Name = overlay.Name
	}
	if overlay.Namespace != "" {
		merged.Namespace = overlay.Namespace
	}
	// An importing profile inherits its parent's icon unless it names its own,
	// so a family like jms.* keeps one mark without repeating it in every file.
	if overlay.Icon != "" {
		merged.Icon = overlay.Icon
	}
	if overlay.Provider.Type != "" {
		merged.Provider.Type = overlay.Provider.Type
	}
	if overlay.Provider.Connection != "" {
		merged.Provider.Connection = overlay.Provider.Connection
	}
	merged.Provider.Options = mergeMap(merged.Provider.Options, overlay.Provider.Options)
	if len(base.Spans) > 0 || len(overlay.Spans) > 0 {
		merged.Spans = maps.Clone(base.Spans)
		if merged.Spans == nil {
			merged.Spans = query.SpanMappings{}
		}
		for key, value := range overlay.Spans {
			merged.Spans[key] = value
		}
	}
	if overlay.Query != "" {
		merged.Query, merged.QueryFile, merged.QueryDir = overlay.Query, overlay.QueryFile, overlay.QueryDir
	}
	if overlay.Search != nil {
		merged.Search = overlay.Search
	}
	merged.Params = mergeParams(merged.Params, overlay.Params)
	if len(overlay.Columns) > 0 {
		merged.Columns = slices.Clone(overlay.Columns)
	}
	if len(overlay.Labels) > 0 {
		merged.Labels = maps.Clone(merged.Labels)
		if merged.Labels == nil {
			merged.Labels = map[string]string{}
		}
		for k, v := range overlay.Labels {
			merged.Labels[k] = v
		}
	}
	if overlay.Presenter != nil {
		merged.Presenter = overlay.Presenter
	}
	if len(overlay.Aliases) > 0 {
		merged.Aliases = slices.Clone(overlay.Aliases)
	}
	if len(overlay.Ignore) > 0 {
		merged.Ignore = slices.Clone(overlay.Ignore)
	}
	merged.Filters = mergeFilters(base.Filters, overlay.Filters)
	// An order is one choice of sequence, not a set of columns to blend: half of
	// one order and half of another is an order the author never wrote, and its
	// tiebreaker may not be last — which is exactly the state that makes paging
	// silently unstable.
	if len(overlay.Order) > 0 {
		merged.Order = slices.Clone(overlay.Order)
	}
	if len(overlay.Processors) > 0 {
		merged.Processors = slices.Clone(overlay.Processors)
	}
	if len(overlay.Context) > 0 {
		if merged.Context == nil {
			merged.Context = map[string]query.SubQuery{}
		}
		for name, subquery := range overlay.Context {
			merged.Context[name] = subquery
		}
	}
	if len(overlay.Output) > 0 {
		merged.Output = slices.Clone(overlay.Output)
	}
	if overlay.Render != "" {
		merged.Render = overlay.Render
	}
	if overlay.Series != nil {
		merged.Series = overlay.Series
	}
	if overlay.Trace != nil {
		merged.Top = nil
		merged.Trace = overlay.Trace
	}
	if overlay.Top != nil {
		merged.Trace = nil
		merged.Top = overlay.Top
	}
	merged.Replay = query.MergeReplaySpec(merged.Replay, overlay.Replay)
	merged.Reconcile = query.MergeReconcileConfig(merged.Reconcile, overlay.Reconcile)
	merged.Limits = mergeRowLimits(merged.Limits, overlay.Limits)
	return merged
}

// mergeRowLimits layers the caps one at a time, like provider options: a
// profile that imports a base to raise only its export ceiling keeps the page
// the base declared.
func mergeRowLimits(base, overlay *query.RowLimits) *query.RowLimits {
	if overlay == nil {
		return base
	}
	if base == nil {
		return overlay
	}
	merged := *base
	if overlay.PageSize != 0 {
		merged.PageSize = overlay.PageSize
	}
	if overlay.MaxPageSize != 0 {
		merged.MaxPageSize = overlay.MaxPageSize
	}
	if overlay.MaxExportRows != 0 {
		merged.MaxExportRows = overlay.MaxExportRows
	}
	return &merged
}

func mergeMap(base, overlay map[string]any) map[string]any {
	if len(base) == 0 && len(overlay) == 0 {
		return nil
	}
	merged := make(map[string]any, len(base)+len(overlay))
	for key, value := range base {
		merged[key] = value
	}
	for key, value := range overlay {
		baseMap, baseOK := merged[key].(map[string]any)
		overlayMap, overlayOK := value.(map[string]any)
		if baseOK && overlayOK {
			merged[key] = mergeMap(baseMap, overlayMap)
			continue
		}
		merged[key] = value
	}
	return merged
}

func mergeParams(base, overlay []query.ParamDef) []query.ParamDef {
	merged := slices.Clone(base)
	for _, incoming := range overlay {
		index := slices.IndexFunc(merged, func(existing query.ParamDef) bool { return existing.Name == incoming.Name })
		if index < 0 {
			merged = append(merged, incoming)
			continue
		}
		merged[index] = mergeParam(merged[index], incoming)
	}
	return merged
}

// mergeFilters accumulates filters down an import chain: an importer adds its
// own to the ones it inherits, and a filter it names like an inherited one
// replaces that filter in place.
func mergeFilters(base, overlay []query.FilterDef) []query.FilterDef {
	merged := slices.Clone(base)
	for _, incoming := range overlay {
		index := -1
		if incoming.Name != "" {
			index = slices.IndexFunc(merged, func(existing query.FilterDef) bool { return existing.Name == incoming.Name })
		}
		if index < 0 {
			merged = append(merged, incoming)
			continue
		}
		merged[index] = incoming
	}
	return merged
}

func mergeParam(base, overlay query.ParamDef) query.ParamDef {
	if overlay.Label != "" {
		base.Label = overlay.Label
	}
	if overlay.Type != "" {
		base.Type = overlay.Type
	}
	if overlay.Role != "" {
		base.Role = overlay.Role
	}
	if overlay.Default != nil {
		base.Default = overlay.Default
	}
	if len(overlay.Options) > 0 {
		base.Options = slices.Clone(overlay.Options)
	}
	if overlay.Field != "" {
		base.Field = overlay.Field
	}
	base.Required = base.Required || overlay.Required
	if overlay.Description != "" {
		base.Description = overlay.Description
	}
	if overlay.Template != "" {
		base.Template = overlay.Template
	}
	return base
}
