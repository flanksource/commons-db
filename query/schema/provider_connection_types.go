package schema

import "slices"

// ProviderConnectionTypes returns the connection types a profile provider can
// run against — the same table the profile form's connection picker scopes by —
// and false for a provider with no mapping. The slice is a copy.
func ProviderConnectionTypes(providerType string) ([]string, bool) {
	types, ok := providerConnectionTypes[providerType]
	return slices.Clone(types), ok
}
