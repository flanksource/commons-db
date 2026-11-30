// Package recordserve serves the API of a record results store read-only: the
// <prefix>/<kind> result profiles and the profile OpenAPI document, as one
// handler a host mounts under a path of its own. It is traceserve without the
// sessions API, for a store of recorded query results (recordresults) rather
// than trace captures. gavel mounts it over a fixture run's record store.
package recordserve

import (
	"errors"
	"net/http"

	"github.com/spf13/cobra"

	"github.com/flanksource/commons-db/cmd/query/profiles"
	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/query/profilestore"

	// A store's result profiles page through the sqlite provider.
	_ "github.com/flanksource/commons-db/query/providers/sqlite"
	"github.com/flanksource/commons-db/recordstore/recordresults"
)

// APIPrefix is where the result profiles are served under the mount.
const APIPrefix = "/api/v1"

// Handler serves registry's result profiles, rooted at the path the host
// mounts it at (strip that prefix before it):
//
//	GET /api/openapi.json                   the result profiles
//	GET /api/v1/profile/{prefix}%2F{kind}   a page of a stream (?stream, ?limit, ?offset, ?sort)
//
// Every other path is 404.
func Handler(registry *recordresults.Registry) (http.Handler, error) {
	if registry == nil {
		return nil, errors.New("serve record store: an open registry is required")
	}
	store := func() (profilestore.Store, error) { return registry, nil }
	queryContext := dbcontext.New().WithConnectionResolver(registry.ResolveConnection)
	service, err := profiles.New(profiles.Options{
		Store: store, Context: func() dbcontext.Context { return queryContext },
		DecodeBody: profiles.DecodeRequestBody, BeforeExecute: registry.BeforeExecute,
	})
	if err != nil {
		return nil, err
	}
	openAPI, err := service.OpenAPIHandler(&cobra.Command{Use: "query"}, nil)
	if err != nil {
		return nil, err
	}
	rest := http.NewServeMux()
	rest.Handle("GET /api/openapi.json", openAPI)
	rest.Handle("/", http.NotFoundHandler())
	return service.Handler(APIPrefix, rest)
}
