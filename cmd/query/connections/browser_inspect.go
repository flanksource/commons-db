package connections

// Source inspection for the connection browser: the schema/catalog trees the
// query editor autocompletes from. Split out of browser.go.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	dbconnection "github.com/flanksource/commons-db/connection"
	dbcontext "github.com/flanksource/commons-db/context"
	opensearchinspect "github.com/flanksource/commons-db/inspect/opensearch"
	sqlinspect "github.com/flanksource/commons-db/inspect/sql"
	"github.com/flanksource/commons-db/logs/opensearch"
	"github.com/flanksource/commons-db/models"
)

const sqlServerUsingDefaultDatabase = 4063

type sqlClientOptions struct {
	Database                        string
	UseDefaultDatabaseOnUnavailable bool
}

type sqlErrorNumber interface {
	SQLErrorNumber() int32
}

func (h *connectionBrowserHandler) serveInspection(w http.ResponseWriter, r *http.Request, conn *models.Connection) {
	refresh, err := inspectionRefresh(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ctx, cancel := inspectionContext(r.Context(), conn.Type, 15*time.Second)
	defer cancel()
	inspection, err := h.inspectConnection(ctx, conn, r.URL.Query().Get("database"), r.URL.Query().Get("target"), r.URL.Query().Get("targetKind"), refresh)
	if err != nil {
		http.Error(w, sanitizeConnectionError(err, conn), http.StatusUnprocessableEntity)
		return
	}
	writeJSON(w, inspection)
}

func inspectionRefresh(r *http.Request) (bool, error) {
	raw := strings.TrimSpace(r.URL.Query().Get("refresh"))
	if raw == "" {
		return false, nil
	}
	refresh, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("inspection refresh must be true or false")
	}
	return refresh, nil
}

func inspectionContext(parent context.Context, connectionType string, timeout time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	if connectionType == models.ConnectionTypeClickHouse {
		return contextWithoutDeadline{Context: ctx}, cancel
	}
	return ctx, cancel
}

// WORKAROUND(clickhouse-readonly-deadline): Hide the deadline so clickhouse-go does not send max_execution_time to read-only users.
// Correct fix: clickhouse-go should expose a way to disable deadline-derived server settings while preserving client cancellation.
// Ref: https://github.com/ClickHouse/clickhouse-go/blob/v2.46.0/context.go#L222-L241
type contextWithoutDeadline struct {
	context.Context
}

func (contextWithoutDeadline) Deadline() (time.Time, bool) {
	return time.Time{}, false
}

func (h *connectionBrowserHandler) inspectConnection(ctx context.Context, conn *models.Connection, database, targetName, targetKind string, refresh bool) (browserInspection, error) {
	switch conn.Type {
	case models.ConnectionTypePostgres, models.ConnectionTypeMySQL, models.ConnectionTypeSQLServer, models.ConnectionTypeClickHouse, models.ConnectionTypeSQLite:
		catalog, err := h.inspectSQL(ctx, conn, database, refresh)
		if err != nil {
			return browserInspection{}, err
		}
		return sqlBrowserInspection(conn.Type, catalog), nil
	case models.ConnectionTypeOpenSearch, models.ConnectionTypeElasticSearch, models.ConnectionTypeOpenTelemetry:
		requestCtx := h.ctx.Wrap(ctx)
		searcher, err := h.inspectionOpenSearchSearcher(requestCtx, conn)
		if err != nil {
			return browserInspection{}, err
		}
		inspector, err := opensearchinspect.New(searcher.GetRawClient(), opensearchinspect.Options{
			CacheKey: searcher.InspectionKey(),
		})
		if err != nil {
			return browserInspection{}, err
		}
		targets, err := inspector.Targets(ctx, opensearchinspect.TargetRequest{Refresh: refresh})
		if err != nil {
			return browserInspection{}, err
		}
		inspection := browserInspection{Kind: "opensearch", Targets: targets.Targets, Nodes: catalogNodesForOpenSearch(targets.Targets), Truncated: targets.Truncated, TruncateReason: targets.TruncateReason, Cache: targets.Cache}
		if targetName == "" {
			return inspection, nil
		}
		var selected *opensearchinspect.Target
		for i := range targets.Targets {
			if targets.Targets[i].Name == targetName && targets.Targets[i].Kind == targetKind {
				selected = &targets.Targets[i]
				break
			}
		}
		// A wildcard is a target by construction — `_field_caps` resolves it — so
		// an author can type one the enumeration never listed, which matters when
		// the target list was truncated. A concrete name still has to exist.
		if selected == nil && strings.Contains(targetName, "*") {
			selected = &opensearchinspect.Target{Name: targetName, Kind: "pattern"}
		}
		if selected == nil {
			return browserInspection{}, fmt.Errorf("OpenSearch target %q (%s) was not discovered", targetName, targetKind)
		}
		fields, err := inspector.Fields(ctx, opensearchinspect.FieldRequest{Target: *selected, Refresh: refresh})
		if err != nil {
			return browserInspection{}, err
		}
		fields, err = withDateFormats(ctx, inspector, fields, refresh)
		if err != nil {
			return browserInspection{}, err
		}
		inspection.Selected = &fields
		inspection.Cache = fields.Cache
		return inspection, nil
	default:
		return browserInspection{}, fmt.Errorf("connection type %q does not support inspection", conn.Type)
	}
}

// withDateFormats carries each date field's mapping format onto the catalog.
//
// `_field_caps` says a field is a date and nothing about what it stores; the
// format ("epoch_millis", ISO 8601, a chain of both) lives only in the mapping.
// The query builder's time-field row has to show it: a numeric time field needs
// an epoch unit chosen by the author, and a native date's unit is the
// mapping's own, so the row reports it instead of leaving it to be guessed.
func withDateFormats(ctx context.Context, inspector *opensearchinspect.Inspector, catalog opensearchinspect.FieldCatalog, refresh bool) (opensearchinspect.FieldCatalog, error) {
	var names []string
	for _, field := range catalog.Fields {
		if len(field.Types) == 1 && (field.Types[0] == "date" || field.Types[0] == "date_nanos") {
			names = append(names, field.Name)
		}
	}
	if len(names) == 0 {
		return catalog, nil
	}
	formatted, err := inspector.Fields(ctx, opensearchinspect.FieldRequest{Target: catalog.Target, Names: names, IncludeFormats: true, Refresh: refresh})
	if err != nil {
		return opensearchinspect.FieldCatalog{}, fmt.Errorf("read date field formats: %w", err)
	}
	byName := make(map[string]opensearchinspect.Field, len(formatted.Fields))
	for _, field := range formatted.Fields {
		byName[field.Name] = field
	}
	for i, field := range catalog.Fields {
		if known, ok := byName[field.Name]; ok {
			catalog.Fields[i].Format = known.Format
			catalog.Fields[i].FormatConflicting = known.FormatConflicting
		}
	}
	return catalog, nil
}

func sqlBrowserInspection(connectionType string, catalog sqlinspect.Catalog) browserInspection {
	// A SQLite connection is one file. Offering its schema as a database to
	// select makes the console send a switch the connection refuses.
	if connectionType == models.ConnectionTypeSQLite {
		catalog.Database, catalog.Databases = "", nil
	}
	return browserInspection{
		Kind: "sql", Driver: catalog.Driver, Dialect: sqlDialect(connectionType), Database: catalog.Database, Databases: catalog.Databases,
		DefaultSchema: catalog.DefaultSchema, Capabilities: &catalog.Capabilities,
		Schemas: catalog.Schemas, Nodes: catalogNodesForSQL(connectionType, catalog),
		Truncated: catalog.Truncated, TruncateReason: catalog.TruncateReason, Cache: catalog.Cache,
	}
}

func (h *connectionBrowserHandler) inspectionOpenSearchSearcher(ctx dbcontext.Context, conn *models.Connection) (*opensearch.Searcher, error) {
	backend, err := resolveOpenSearchConnection(ctx, conn)
	if err != nil {
		return nil, err
	}
	return h.openSearchSearcher(ctx, backend)
}

// resolveOpenSearchConnection is the connection a searcher for conn is built from: the
// one an OpenTelemetry connection nests, else conn itself.
func resolveOpenSearchConnection(ctx dbcontext.Context, conn *models.Connection) (*models.Connection, error) {
	if openSearchDirect(conn.Type) {
		return conn, nil
	}
	outer, err := dbconnection.NewOpenTelemetry(conn)
	if err != nil {
		return nil, err
	}
	return outer.ResolveOpenSearch(ctx)
}

func (h *connectionBrowserHandler) inspectSQL(ctx context.Context, conn *models.Connection, database string, refresh bool) (sqlinspect.Catalog, error) {
	key := fmt.Sprintf("%s:connection:%s:%d:%s:%s", h.ctx.ConnectionCacheScope(), conn.ID, conn.UpdatedAt.UnixNano(), conn.Type, database)
	catalog, err := sqlinspect.Inspect(ctx, nil, conn.Type, sqlinspect.Options{
		CacheKey: key,
		Refresh:  refresh,
		Open: func(loadContext context.Context) (*sql.DB, error) {
			return h.sqlClient(loadContext, conn, sqlClientOptions{Database: database, UseDefaultDatabaseOnUnavailable: true})
		},
	})
	if err != nil && (catalog.Cache == nil || !catalog.Cache.Cached) {
		return sqlinspect.Catalog{}, err
	}
	return catalog, nil
}

func (h *connectionBrowserHandler) sqlClient(ctx context.Context, conn *models.Connection, options sqlClientOptions) (*sql.DB, error) {
	var sqlConn dbconnection.SQLConnection
	if err := sqlConn.FromModel(*conn); err != nil {
		return nil, err
	}
	database := strings.TrimSpace(options.Database)
	client, err := h.openSQLClient(ctx, sqlConn)
	if err != nil {
		return nil, err
	}
	if conn.Type == models.ConnectionTypeSQLServer && (options.UseDefaultDatabaseOnUnavailable || database != "") {
		if err := client.PingContext(ctx); err != nil {
			client.Close()
			if !isSQLServerDatabaseUnavailable(err) {
				return nil, err
			}
			sqlConn, err = sqlConn.UseDefaultDatabase()
			if err != nil {
				return nil, err
			}
			client, err = h.openSQLClient(ctx, sqlConn)
			if err != nil {
				return nil, err
			}
			if err := client.PingContext(ctx); err != nil {
				client.Close()
				return nil, err
			}
		}
	}
	if database == "" {
		return client, nil
	}
	databases, err := sqlinspect.ListDatabases(ctx, client, conn.Type)
	if err != nil {
		client.Close()
		return nil, err
	}
	if !slices.Contains(databases, database) {
		client.Close()
		return nil, fmt.Errorf("SQL database %q was not discovered", database)
	}
	client.Close()
	sqlConn, err = sqlConn.UseDatabase(database)
	if err != nil {
		return nil, err
	}
	return h.openSQLClient(ctx, sqlConn)
}

func isSQLServerDatabaseUnavailable(err error) bool {
	var sqlError sqlErrorNumber
	return errors.As(err, &sqlError) && sqlError.SQLErrorNumber() == sqlServerUsingDefaultDatabase
}

func sqlDialect(connType string) string {
	switch connType {
	case models.ConnectionTypePostgres:
		return "postgresql"
	case models.ConnectionTypeMySQL:
		return "mysql"
	case models.ConnectionTypeSQLServer:
		return "mssql"
	default:
		return "standard"
	}
}
