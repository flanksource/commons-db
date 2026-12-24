package query

import (
	stdcontext "context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"strings"
	"time"

	"github.com/flanksource/commons-db/connection"
	"github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/inspect"
	"github.com/flanksource/commons-db/query/esdsl"
)

type FilterValueLookupRequest struct {
	Profile    Profile
	Input      map[string]any
	Key        string
	Search     string
	Limit      int
	Inspection InspectionOptions
	FilterValueScope
}

type cachedFilterValues struct {
	Options []FilterOption
	Total   *Total
}

var filterValueCache = inspect.NewMemo(inspect.MemoOptions[cachedFilterValues]{
	Policy: inspect.Policy(inspect.CacheClassFilterValues),
	Weight: func(values cachedFilterValues) int { return len(values.Options) },
})

// traceValueCache holds the values of a moving window, which are worth keeping
// for as long as they were expensive to find.
var traceValueCache = inspect.NewMemo(inspect.MemoOptions[cachedFilterValues]{
	Policy: inspect.Policy(inspect.CacheClassTraceValues),
	Weight: func(values cachedFilterValues) int { return len(values.Options) },
})

// resolveProfileInput turns one request's input into the values exposed to the
// query template and the native include/exclude clauses the provider applies.
// Column filters (filter.<column>) and tri-state list params both land in the
// same []ColumnFilterValue, so an exclusion has exactly one transport whichever
// end of the profile declared it. Column filters come first, then params in
// declaration order, so a request builds the same body every time.
//
// now is the clock date-math params resolve against, injected so a paged walk
// can hand every page the instant its first page picked.
func resolveProfileInput(ctx context.Context, profile Profile, input map[string]any, now time.Time) (map[string]any, []ColumnFilterValue, error) {
	profileParams, filters, err := partitionProfileInput(profile, input)
	if err != nil {
		return nil, nil, err
	}
	resolved, paramFilters, err := resolveParams(ctx, profile.Params, profileParams, now)
	if err != nil {
		return nil, nil, err
	}
	for index, filter := range paramFilters {
		if paramFilters[index], err = translateParamFilter(profile, filter); err != nil {
			return nil, nil, err
		}
	}
	return resolved, append(filters, paramFilters...), nil
}

// translateParamFilter moves a param's selection from the row path it names to
// the backend field behind it — the same translation ParamFilterBindings
// describes, so the filter applied is the one its lookup offers values for.
func translateParamFilter(profile Profile, filter ColumnFilterValue) (ColumnFilterValue, error) {
	translated, err := translateParamField(profile, filter.Key, filter.Field)
	if err != nil {
		return ColumnFilterValue{}, err
	}
	filter.Field, filter.Nested, filter.Where = translated.Target.Field, translated.Nested, translated.Target.Where
	return filter, nil
}

func partitionProfileInput(profile Profile, input map[string]any) (map[string]any, []ColumnFilterValue, error) {
	columns, err := profile.ColumnFilterBindings()
	if err != nil {
		return nil, nil, err
	}
	runtime, err := profile.RuntimeFilterBindings()
	if err != nil {
		return nil, nil, err
	}
	bindings := append(columns, runtime...)
	byKey := make(map[string]ColumnFilterBinding, len(bindings))
	for _, binding := range bindings {
		byKey[binding.Key] = binding
	}
	if _, declared := byKey[TraceScopeKey]; !declared {
		scope, ok, err := profile.traceScopeBinding()
		if err != nil {
			return nil, nil, err
		}
		if ok {
			bindings = append(bindings, scope)
			byKey[TraceScopeKey] = scope
		}
	}
	params := make(map[string]any, len(input))
	values := make(map[string]ColumnFilterValue, len(bindings))
	for key, value := range input {
		binding, isFilter := byKey[key]
		if !isFilter {
			// Only a "filter."-prefixed key claims to be a column filter, so one
			// that matches no binding is a mistake worth naming rather than a
			// param the profile happens not to declare.
			if strings.HasPrefix(key, ColumnFilterPrefix) {
				return nil, nil, fmt.Errorf("column filter %q is not supported by profile %q", key, profile.Name)
			}
			params[key] = value
			continue
		}
		selection, err := binding.resolveSelection(value)
		if err != nil {
			return nil, nil, fmt.Errorf("column filter %q: %w", key, err)
		}
		if selection.IsZero() {
			continue
		}
		values[key] = selection
	}
	filters := make([]ColumnFilterValue, 0, len(values))
	for _, binding := range bindings {
		value, ok := values[binding.Key]
		if !ok && binding.Default != "" {
			// A default stands in for the request that named nothing, so it is
			// read under the binding's own grammar rather than trusted as a
			// pre-parsed value — a default that cannot be selected by hand is a
			// default nobody could have reproduced.
			defaulted, err := binding.resolveSelection(binding.Default)
			if err != nil {
				return nil, nil, fmt.Errorf("column filter %q default: %w", binding.Key, err)
			}
			value, ok = defaulted, !defaulted.IsZero()
		}
		if ok {
			filters = append(filters, value)
		}
	}
	return params, filters, nil
}

// resolveSelection parses one request value and stamps the binding's identity
// onto it, which is what every consumer downstream reads it by.
func (b ColumnFilterBinding) resolveSelection(value any) (ColumnFilterValue, error) {
	selection, err := b.parseSelection(value)
	if err != nil {
		return ColumnFilterValue{}, err
	}
	selection.Column, selection.Key, selection.Field = b.Column, b.Key, b.Field
	selection.Nested, selection.Where, selection.Array = b.Nested, b.Where, b.Array
	return selection, nil
}

func LookupFilterValues(ctx context.Context, request FilterValueLookupRequest) ([]FilterOption, *Total, error) {
	profile := request.Profile
	if err := profile.Validate(); err != nil {
		return nil, nil, err
	}
	if profile.Namespace != "" {
		ctx = ctx.WithNamespace(profile.Namespace)
	}
	resolved, filters, err := resolveProfileInput(ctx, profile, request.Input, time.Now())
	if err != nil {
		return nil, nil, profileError(profile, err)
	}
	lookup, err := profileFilterValueSearch(profile, request)
	if err != nil {
		return nil, nil, err
	}
	// An enumerated filter already carries the answer, so asking the backend
	// would be a round trip whose result is sitting in the profile. It is
	// deliberately served whole: `options` names the values that exist, so
	// withholding some of them would answer a different question than the one
	// the author wrote.
	if len(lookup.Binding.Options) > 0 {
		return enumeratedFilterOptions(lookup.Binding.Options, lookup.Search)
	}
	if (request.Latest || request.Where != nil || request.CacheAs != "") && profile.Provider.Type != "opentelemetry" {
		return nil, nil, fmt.Errorf("provider %q cannot list the values of a scoped span search", profile.Provider.Type)
	}
	provider, err := GetProvider(profile.Provider.Type)
	if err != nil {
		return nil, nil, err
	}
	lookupProvider, ok := provider.(FilterLookupProvider)
	if !ok {
		return nil, nil, fmt.Errorf("provider %q does not support column filter lookups", profile.Provider.Type)
	}
	req, err := buildProviderRequest(ctx, providerRequestInput{Provider: provider, Config: profile.Provider, Query: profile.Query, Search: profile.Search, Spans: profile.Spans, Defs: profile.Params, Resolved: resolved})
	if err != nil {
		return nil, nil, profileError(profile, err)
	}
	req.Filters = siblingFilters(filters, request.Key)
	req.Labels = profile.Labels
	req.Inspection = request.Inspection
	return lookupCachedFilterValues(ctx, lookupProvider, req, lookup)
}

func profileFilterValueSearch(profile Profile, request FilterValueLookupRequest) (FilterValueSearch, error) {
	binding, err := profile.filterBinding(request.Key)
	if err != nil {
		return FilterValueSearch{}, err
	}
	if !binding.Kind.Lookupable() {
		return FilterValueSearch{}, fmt.Errorf("filter %q is a %s filter and has no values to list", request.Key, binding.Kind.Normalized())
	}
	limit := request.Limit
	// A declared limit narrows what the caller asked for; it never widens it.
	// The guard is on the binding rather than the caller because a binding
	// nobody declared — every inferred one, and every one the connection browser
	// builds — must keep answering the size its caller chose.
	if binding.Limit > 0 && (limit <= 0 || binding.Limit < limit) {
		limit = binding.Limit
	}
	return FilterValueSearch{Binding: binding, Search: request.Search, Limit: limit, FilterValueScope: request.FilterValueScope}, nil
}

func enumeratedFilterOptions(values []string, search string) ([]FilterOption, *Total, error) {
	options := make([]FilterOption, 0, len(values))
	for _, option := range values {
		if search == "" || strings.Contains(strings.ToLower(option), strings.ToLower(search)) {
			options = append(options, FilterOption{Value: option})
		}
	}
	// An enumerated filter is the whole set by construction, so the count is
	// the number and not an estimate of it.
	return options, &Total{Value: int64(len(options)), Exact: true}, nil
}

// siblingFilters drops the filter being looked up: it must not narrow its own
// options, or a chosen value would hide every alternative. Every other active
// selection — column or param — still scopes the question.
func siblingFilters(filters []ColumnFilterValue, key string) []ColumnFilterValue {
	siblings := make([]ColumnFilterValue, 0, len(filters))
	for _, filter := range filters {
		if filter.Key != key {
			siblings = append(siblings, filter)
		}
	}
	return siblings
}

func lookupFilterValues(ctx context.Context, provider FilterLookupProvider, req ProviderRequest, lookup FilterValueSearch) ([]FilterOption, *Total, error) {
	ctx, req, operation, err := prepareConnectionOperation(ctx, req)
	if err != nil {
		return nil, nil, err
	}
	options, total, err := provider.LookupFilterValues(ctx, req, lookup)
	operation.Finish(len(options), err)
	return options, total, err
}

func lookupCachedFilterValues(ctx context.Context, provider FilterLookupProvider, req ProviderRequest, lookup FilterValueSearch) ([]FilterOption, *Total, error) {
	// The newest values are asked for because they change, and take as long as
	// the caller allows rather than the cache's fill timeout.
	if lookup.Latest {
		return lookupFilterValues(ctx, provider, req, lookup)
	}
	key := lookup.Binding.Key
	capabilities, err := filterValueCapabilityFingerprint(ctx, req, lookup.Binding)
	if err != nil {
		return nil, nil, err
	}
	identity, err := ctx.ConnectionCacheIdentity(req.Connection)
	if err != nil {
		return nil, nil, fmt.Errorf("filter %q connection identity: %w", key, err)
	}
	cacheKey, err := filterValueCacheKey(filterValueCacheIdentity{
		Connection: identity, Provider: filterLookupProviderIdentity(provider), Capabilities: capabilities,
	}, req, lookup)
	if err != nil {
		return nil, nil, err
	}
	cache := filterValueCache
	if lookup.CacheAs != "" {
		cache = traceValueCache
	}
	result, err := cache.Get(ctx, inspect.GetOptions[cachedFilterValues]{
		Key: cacheKey, Refresh: req.Inspection.Refresh,
		Load: func(fillContext stdcontext.Context) (cachedFilterValues, error) {
			lookup := lookup
			if lookup.Within != nil {
				within, err := lookup.Within(fillContext)
				if err != nil {
					return cachedFilterValues{}, err
				}
				lookup.Where = esdsl.AllOf(lookup.Where, within)
			}
			options, total, err := lookupFilterValues(ctx.Wrap(fillContext), provider, req, lookup)
			return cachedFilterValues{Options: options, Total: total}, err
		},
	})
	if err != nil && !result.Cache.Cached {
		return nil, nil, err
	}
	return result.Value.Options, result.Value.Total, nil
}

func filterValueCapabilityFingerprint(ctx context.Context, req ProviderRequest, binding ColumnFilterBinding) (string, error) {
	requiresArrayCapability := binding.Array
	for _, filter := range req.Filters {
		requiresArrayCapability = requiresArrayCapability || (filter.Array && !filter.IsZero())
	}
	if !requiresArrayCapability {
		return "", nil
	}
	capabilities, err := RequireBackendCapability(ctx, req, connection.BackendCapabilityArrayFilters)
	if err != nil {
		return "", fmt.Errorf("filter %q: %w", binding.Key, err)
	}
	fingerprint, err := capabilities.Fingerprint()
	if err != nil {
		return "", fmt.Errorf("filter %q backend capabilities: %w", binding.Key, err)
	}
	return fingerprint, nil
}

// filterValueCacheIdentity is what, beyond the request, distinguishes one
// cached lookup from another: the connection, the provider instance, and the
// backend capabilities the lookup relied on.
type filterValueCacheIdentity struct {
	Connection   string
	Provider     string
	Capabilities string
}

func filterValueCacheKey(identity filterValueCacheIdentity, req ProviderRequest, lookup FilterValueSearch) (string, error) {
	if lookup.CacheAs != "" {
		lookup.Where = nil
		req.Params = maps.Clone(req.Params)
		maps.DeleteFunc(req.Params, func(name string, _ any) bool {
			return req.ParamRoles[name] == ParamRoleTimeFrom || req.ParamRoles[name] == ParamRoleTimeTo
		})
	}
	payload, err := json.Marshal(struct {
		Identity         string
		ProviderIdentity string
		Capabilities     string
		Provider         string
		Query            string
		CanonicalSearch  *esdsl.Search
		Spans            SpanMappings
		QueryArgs        []any
		QueryIdentifiers []string
		Options          map[string]any
		Params           map[string]any
		ParamRoles       map[string]ParamRole
		TemplatedParams  []string
		Filters          []ColumnFilterValue
		Labels           map[string]string
		Binding          ColumnFilterBinding
		Search           string
		Limit            int
		Scope            FilterValueScope
	}{
		Identity: identity.Connection, ProviderIdentity: identity.Provider, Capabilities: identity.Capabilities,
		Provider: req.Provider, Query: req.Query, QueryArgs: req.QueryArgs,
		CanonicalSearch: req.Search, Spans: req.Spans,
		QueryIdentifiers: req.QueryIdentifiers,
		Options:          req.Options, Params: req.Params, ParamRoles: req.ParamRoles,
		TemplatedParams: req.TemplatedParams, Filters: req.Filters, Labels: req.Labels,
		Binding: lookup.Binding, Search: lookup.Search, Limit: lookup.Limit,
		Scope: lookup.FilterValueScope,
	})
	if err != nil {
		return "", fmt.Errorf("encode filter value cache key: %w", err)
	}
	return fmt.Sprintf("filter-values:%x", sha256.Sum256(payload)), nil
}

func filterLookupProviderIdentity(provider FilterLookupProvider) string {
	value := reflect.ValueOf(provider)
	if value.Kind() == reflect.Pointer && !value.IsNil() {
		return fmt.Sprintf("%T:%x", provider, value.Pointer())
	}
	return fmt.Sprintf("%T:%#v", provider, provider)
}

// ResolveColumnFilters resolves filter.<column> request values against a
// profile's columns, for a caller that assembled the profile itself rather than
// loading a stored one — the connection browser, which infers its columns from
// the rows a first, unfiltered run returned. Params are not resolved here: an
// assembled profile declares none.
func ResolveColumnFilters(profile Profile, input map[string]any) ([]ColumnFilterValue, error) {
	_, filters, err := partitionProfileInput(profile, input)
	if err != nil {
		return nil, err
	}
	return filters, nil
}
