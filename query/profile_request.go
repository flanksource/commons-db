package query

import (
	"time"

	"github.com/flanksource/commons-db/context"
)

// ResolveProfileRequest applies the same typed inputs and hidden filters as a profile lookup.
func ResolveProfileRequest(ctx context.Context, profile Profile, input map[string]any) (ProviderRequest, error) {
	if err := profile.Validate(); err != nil {
		return ProviderRequest{}, err
	}
	resolved, filters, err := resolveProfileInput(ctx, profile, input, time.Now())
	if err != nil {
		return ProviderRequest{}, profileError(profile, err)
	}
	provider, err := GetProvider(profile.Provider.Type)
	if err != nil {
		return ProviderRequest{}, err
	}
	req, err := buildProviderRequest(ctx, providerRequestInput{Provider: provider, Config: profile.Provider, Query: profile.Query, Search: profile.Search, Spans: profile.Spans, Defs: profile.Params, Resolved: resolved})
	if err != nil {
		return ProviderRequest{}, profileError(profile, err)
	}
	req.Filters, req.Labels = filters, profile.Labels
	return req, nil
}
