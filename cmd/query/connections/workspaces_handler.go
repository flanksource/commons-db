package connections

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/flanksource/clicky/rpc"
	"github.com/flanksource/commons-db/models"
)

const connectionWorkspacesPath = "/api/v1/connections/workspaces"

type workspacesRequest struct {
	// IDs are the connections to discover; empty discovers every one that has
	// something left to find out.
	IDs []string `json:"ids"`
	// Refresh asks again for what is already remembered.
	Refresh bool `json:"refresh"`
}

type workspacesResponse struct {
	Workspaces  []Workspace `json:"workspaces"`
	GeneratedAt time.Time   `json:"generatedAt"`
}

// serveWorkspaces answers GET from what connections say and what was discovered
// before, so listing never contacts a backend. POST is the explicit request to
// discover: it reads addresses held in secrets and asks search clusters what
// they hold.
func (h *connectionDashboardHandler) serveWorkspaces(w http.ResponseWriter, r *http.Request) {
	connections, err := h.listConnections(r.Context(), ListOptions{})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var known map[string]workspaceDiscovery
	var problems map[string]string
	if r.Method == http.MethodPost {
		var request workspacesRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, fmt.Sprintf("decode request body: %v", err), http.StatusBadRequest)
			return
		}
		targets, err := workspaceTargets(connections, request.IDs)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), connectionHealthBatchTimeout)
		defer cancel()
		known, problems, err = h.discoverer.discover(ctx, discoverRequest{All: connections, Targets: targets, Refresh: request.Refresh})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	} else if known, err = h.discoverer.known(r.Context(), connections); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, workspacesResponse{
		Workspaces:  buildWorkspaces(buildWorkspacesOptions{Connections: connections, Known: known, Problems: problems}),
		GeneratedAt: time.Now().UTC(),
	})
}

// workspaceTargets picks the connections ids name, or all of them. An unknown
// id fails: the caller always takes ids from the listing.
func workspaceTargets(connections []*models.Connection, ids []string) ([]*models.Connection, error) {
	var targets []*models.Connection
	seen := map[string]bool{}
	for _, connection := range connections {
		id := connection.ID.String()
		seen[id] = true
		if _, ok := workspaceKinds[connection.Type]; ok && (len(ids) == 0 || slices.Contains(ids, id)) {
			targets = append(targets, connection)
		}
	}
	for _, id := range ids {
		if !seen[id] {
			return nil, fmt.Errorf("connection %q not found", id)
		}
	}
	return targets, nil
}

func addWorkspacesOpenAPI(spec *rpc.OpenAPISpec) {
	text := &rpc.OpenAPISchema{Type: "string"}
	scope := &rpc.OpenAPISchema{Type: "object", Properties: map[string]*rpc.OpenAPISchema{
		"connectionId": text, "reference": text, "label": text, "type": text,
		"database": text, "index": text, "problem": text,
	}}
	workspace := &rpc.OpenAPISchema{Type: "object", Properties: map[string]*rpc.OpenAPISchema{
		"id": text, "kind": text, "host": text, "stage": text, "health": text,
		"tools": {Type: "array", Items: text}, "scopes": {Type: "array", Items: scope},
		"resolved": {Type: "boolean"}, "toolsDiscovered": {Type: "boolean"},
		"discoveredAt": {Type: "string", Format: "date-time"},
	}}
	responses := map[string]rpc.OpenAPIResponse{"200": {
		Description: "Connections grouped by the server or cluster they reach",
		Content: map[string]rpc.OpenAPIMediaType{"application/json": {Schema: &rpc.OpenAPISchema{
			Type: "object", Properties: map[string]*rpc.OpenAPISchema{
				"workspaces":  {Type: "array", Items: workspace},
				"generatedAt": {Type: "string", Format: "date-time"},
			},
		}}},
	}}
	spec.Paths[connectionWorkspacesPath] = rpc.OpenAPIPath{
		"get": {
			Tags: []string{"Connections"}, Summary: "List workspaces",
			Description: "Groups connections by the server or cluster they reach. Contacts no backend: hosts and tools " +
				"come from the connections and from what was discovered before. A connection whose address is " +
				"held in a secret stays on its own, with resolved false, until it is discovered.",
			OperationID: "listConnectionWorkspaces", Responses: responses,
		},
		"post": {
			Tags: []string{"Connections"}, Summary: "Discover workspace hosts and tools",
			Description: "Reads the addresses held in secrets and asks each search cluster whether it holds logs " +
				"and traces, for the named connections or for all. A cluster is asked through one connection after another " +
				"until both are found, as each may see different indexes. The answers are cached until they expire or the " +
				"connection changes; refresh asks again. A connection that cannot be read reports a problem on its scope.",
			OperationID: "discoverConnectionWorkspaces", Responses: responses,
			RequestBody: &rpc.OpenAPIRequestBody{Required: true, Content: map[string]rpc.OpenAPIMediaType{
				"application/json": {Schema: &rpc.OpenAPISchema{Type: "object", Properties: map[string]*rpc.OpenAPISchema{
					"ids": {Type: "array", Items: text}, "refresh": {Type: "boolean"},
				}}},
			}},
		},
	}
}
