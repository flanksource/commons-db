package profiles

import (
	stdcontext "context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/flanksource/clicky/rpc"
	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/profilestore"
	"github.com/flanksource/commons-db/query/tracequery"
)

// tracesPath splits {prefix}/profile/{name}/traces[/{traceId}] into the profile
// and the path tracequery.Handler reads.
func (h *execHandler) tracesPath(path string) (name, tail string, ok bool) {
	rel, ok := strings.CutPrefix(path, h.prefix+"/profile/")
	if !ok {
		return "", "", false
	}
	parts := strings.SplitN(strings.TrimSuffix(rel, "/"), "/", 3)
	if len(parts) < 2 || parts[0] == "" || parts[1] != "traces" {
		return "", "", false
	}
	name, err := url.PathUnescape(parts[0])
	if err != nil {
		return "", "", false
	}
	return name, "/" + strings.Join(parts[2:], ""), true
}

// serveTraces searches the traces of a span profile, or opens one, held to the
// profile's own search and host-set params.
func (h *execHandler) serveTraces(w http.ResponseWriter, r *http.Request, name, tail string) {
	setCORSHeaders(w)
	profile, ok := h.resolveProfile(w, r, name)
	if !ok {
		return
	}
	if h.prepare != nil {
		release, err := profilestore.PrepareReads(r.Context(), h.prepare, []profilestore.ReadRequest{{Profile: profile, Params: map[string]any{}}})
		if err != nil {
			writePrepareError(w, err)
			return
		}
		defer release()
	}
	service := tracequery.Service{Profile: func(ctx stdcontext.Context, request tracequery.Request) (dbcontext.Context, query.Profile, error) {
		if request.Index != "" || request.Format != "" {
			return dbcontext.Context{}, query.Profile{}, errors.New("a profile names its own index and format")
		}
		return h.ctx.Wrap(ctx), profile, nil
	}}
	traces := r.Clone(r.Context())
	traces.URL.Path, traces.URL.RawPath = tail, ""
	values := traces.URL.Query()
	values.Del(ConnectionParam)
	traces.URL.RawQuery = values.Encode()
	tracequery.Handler(service, profile.Name).ServeHTTP(w, traces)
}

// addProfileTraces documents the trace routes of a profile tracequery can
// search.
func addProfileTraces(spec *rpc.OpenAPISpec, profile query.Profile, path string) {
	if profile.RenderMode() != query.RenderTraces || !tracequery.Searchable(profile) {
		return
	}
	parameters := []rpc.OpenAPIParameter{}
	properties := rpc.SchemaForStruct(tracequery.Request{}).Properties
	for _, name := range slices.Sorted(maps.Keys(properties)) {
		schema := properties[name]
		if slices.Contains([]string{"source", "run", "index", "format"}, name) {
			continue
		}
		if schema.Type == "object" {
			schema = &rpc.OpenAPISchema{Type: "string", Description: "JSON object mapping values to include or exclude"}
		}
		parameters = append(parameters, rpc.OpenAPIParameter{Name: name, In: "query", Schema: schema})
	}
	responses := func(result any) map[string]rpc.OpenAPIResponse {
		return map[string]rpc.OpenAPIResponse{
			"200": {Description: "Trace result", Content: map[string]rpc.OpenAPIMediaType{"application/json": {Schema: rpc.SchemaForStruct(result)}}},
			"400": {Description: "Invalid trace query or unavailable source"},
			"404": {Description: "Profile or trace not found"},
			"504": {Description: "The search took too long"},
		}
	}
	key := SurfaceKey(profile.Name)
	spec.Paths[path+"/traces"] = rpc.OpenAPIPath{"get": {
		Tags: []string{"Profiles"}, OperationID: key + "-traces", Summary: fmt.Sprintf("Search the traces of %s", profile.Name),
		Parameters: parameters, Responses: responses(tracequery.SearchResult{}),
		Clicky: &rpc.ClickyOperationMeta{Surface: key, Verb: "traces"},
	}}
	traceID := rpc.OpenAPIParameter{Name: "traceId", In: "path", Required: true, Schema: &rpc.OpenAPISchema{Type: "string"}}
	spec.Paths[path+"/traces/{traceId}"] = rpc.OpenAPIPath{"get": {
		Tags: []string{"Profiles"}, OperationID: key + "-trace", Summary: fmt.Sprintf("Open one trace of %s", profile.Name),
		Parameters: append(slices.Clone(parameters), traceID), Responses: responses(tracequery.Detail{}),
		Clicky: &rpc.ClickyOperationMeta{Surface: key, Verb: "trace"},
	}}
}
