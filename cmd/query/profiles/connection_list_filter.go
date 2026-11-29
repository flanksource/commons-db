package profiles

import (
	"fmt"
	"strings"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/profilestore"
)

// filterProfilesByConnection keeps the profiles that run against one of the
// connections in selection, a comma-separated list of references in any form a
// profile may use (bare name, namespace/name, id).
//
// Both sides are resolved to a stored connection and compared by id, so a
// profile that says connection://OS is found by a selection of
// connection://opensearch/OS. A profile's connection is its effective one, as
// Resolve computes it through imports. A profile whose connection is empty, an
// inline DSN, unresolvable, or whose imports cannot be resolved uses no stored
// connection and is therefore not kept; a selected reference that names no
// connection matches nothing. An empty selection keeps every profile.
func filterProfilesByConnection(
	ctx dbcontext.Context,
	store profilestore.Store,
	profiles []query.Profile,
	selection string,
) ([]query.Profile, error) {
	selected := map[string]bool{}
	byReference := map[string]string{}
	connectionID := func(reference string) (string, error) {
		if id, ok := byReference[reference]; ok {
			return id, nil
		}
		id := ""
		if isConnectionReference(reference) {
			connection, err := findStoredConnection(ctx, reference)
			if err != nil {
				return "", fmt.Errorf("look up connection %q: %w", reference, err)
			}
			if connection != nil {
				id = connection.ID.String()
			}
		}
		byReference[reference] = id
		return id, nil
	}
	chosen := 0
	for _, reference := range strings.Split(selection, ",") {
		reference = strings.TrimSpace(reference)
		if reference == "" {
			continue
		}
		chosen++
		id, err := connectionID(reference)
		if err != nil {
			return nil, err
		}
		if id != "" {
			selected[id] = true
		}
	}
	if chosen == 0 {
		return profiles, nil
	}

	kept := make([]query.Profile, 0, len(profiles))
	for _, profile := range profiles {
		resolved, err := Resolve(ctx, store, profile.Name)
		if err != nil || resolved.Profile.Provider.Connection == "" {
			continue
		}
		id, err := connectionID(resolved.Profile.Provider.Connection)
		if err != nil {
			return nil, err
		}
		if selected[id] {
			kept = append(kept, profile)
		}
	}
	return kept, nil
}
