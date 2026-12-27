package connections

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/flanksource/commons-db/cmd/query/kubecatalog"
	dbcontext "github.com/flanksource/commons-db/context"
	sqlinspect "github.com/flanksource/commons-db/inspect/sql"
	"github.com/flanksource/commons-db/models"
)

const (
	contentDatabase  = "database"
	contentIndex     = "index"
	contentNamespace = "namespace"
)

// browserContents names what a backend holds that its tools can be pointed at.
type browserContents struct {
	Kind  string           `json:"kind"`
	Items []browserContent `json:"items"`
}

type browserContent struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// systemDatabases are the ones a server keeps for itself.
var systemDatabases = map[string][]string{
	models.ConnectionTypeSQLServer:  {"master", "model", "msdb", "tempdb"},
	models.ConnectionTypeMySQL:      {"information_schema", "mysql", "performance_schema", "sys"},
	models.ConnectionTypeClickHouse: {"INFORMATION_SCHEMA", "information_schema", "system"},
}

// serveContents lists a backend's databases, indexes or namespaces by name
// only, where /inspect also reads every schema.
func (h *connectionBrowserHandler) serveContents(w http.ResponseWriter, r *http.Request, conn *models.Connection) {
	ctx, cancel := inspectionContext(r.Context(), conn.Type, 15*time.Second)
	defer cancel()
	contents, err := h.contents(ctx, conn)
	if err != nil {
		http.Error(w, sanitizeConnectionError(err, conn), http.StatusUnprocessableEntity)
		return
	}
	writeJSON(w, contents)
}

func (h *connectionBrowserHandler) contents(ctx context.Context, conn *models.Connection) (browserContents, error) {
	switch conn.Type {
	case models.ConnectionTypePostgres, models.ConnectionTypeMySQL, models.ConnectionTypeSQLServer, models.ConnectionTypeClickHouse:
		names, err := h.databaseNames(ctx, conn)
		return namedContents(contentDatabase, names), err
	case models.ConnectionTypeOpenSearch, models.ConnectionTypeElasticSearch, models.ConnectionTypeOpenTelemetry:
		inspection, err := h.inspectConnection(ctx, conn, "", "", "", false)
		if err != nil {
			return browserContents{}, err
		}
		options, _ := indexOptions(inspection.Targets, "", 0)
		contents := browserContents{Kind: contentIndex, Items: make([]browserContent, 0, len(options))}
		for name, option := range options {
			contents.Items = append(contents.Items, browserContent{Name: name, Description: option.Description})
		}
		slices.SortFunc(contents.Items, func(a, b browserContent) int { return strings.Compare(a.Name, b.Name) })
		return contents, nil
	case models.ConnectionTypeKubernetes:
		names, err := h.namespaceNames(ctx, conn)
		return namedContents(contentNamespace, names), err
	default:
		return browserContents{}, fmt.Errorf("connection type %q has no databases, indexes or namespaces to list", conn.Type)
	}
}

// databaseNames lists the databases the connection may read, the server's own last.
func (h *connectionBrowserHandler) databaseNames(ctx context.Context, conn *models.Connection) ([]string, error) {
	client, err := h.sqlClient(ctx, conn, sqlClientOptions{UseDefaultDatabaseOnUnavailable: true})
	if err != nil {
		return nil, err
	}
	defer client.Close()
	names, err := sqlinspect.ListDatabases(ctx, client, conn.Type)
	if err != nil {
		return nil, err
	}
	var own, system []string
	for _, name := range names {
		if slices.Contains(systemDatabases[conn.Type], name) {
			system = append(system, name)
		} else {
			own = append(own, name)
		}
	}
	return append(own, system...), nil
}

// namespaceNames lists the cluster's namespaces, or the one the connection
// scopes its reads to: any other is one those reads refuse.
func (h *connectionBrowserHandler) namespaceNames(ctx context.Context, conn *models.Connection) ([]string, error) {
	if scoped := strings.TrimSpace(conn.Properties[dbcontext.KubeNamespaceProperty]); scoped != "" {
		return []string{scoped}, nil
	}
	client, err := h.kubernetesCatalogClient(ctx, conn)
	if err != nil {
		return nil, err
	}
	return kubecatalog.ListNamespaces(ctx, client)
}

func namedContents(kind string, names []string) browserContents {
	contents := browserContents{Kind: kind, Items: make([]browserContent, len(names))}
	for i, name := range names {
		contents.Items[i].Name = name
	}
	return contents
}
