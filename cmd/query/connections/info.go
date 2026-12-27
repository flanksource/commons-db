package connections

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/valkey-io/valkey-go"

	dbconnection "github.com/flanksource/commons-db/connection"
	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/types"
	"k8s.io/client-go/kubernetes"
)

type connectionInfo struct {
	Connection   connectionInfoDetails `json:"connection"`
	Server       serverInfo            `json:"server"`
	DiscoveredAt time.Time             `json:"discoveredAt"`
	Cached       bool                  `json:"cached"`
}

type connectionInfoDetails struct {
	Name               string             `json:"name"`
	Type               string             `json:"type"`
	Namespace          string             `json:"namespace,omitempty"`
	ConfiguredEndpoint string             `json:"configuredEndpoint,omitempty"`
	ResolvedEndpoint   string             `json:"resolvedEndpoint,omitempty"`
	ConfiguredUsername string             `json:"configuredUsername,omitempty"`
	ResolvedUsername   string             `json:"resolvedUsername,omitempty"`
	Password           connectionPresence `json:"password"`
	Certificate        connectionPresence `json:"certificate"`
}

type connectionPresence struct {
	Configured bool `json:"configured"`
	Resolved   bool `json:"resolved"`
}

type serverInfo struct {
	Status       string                            `json:"status"`
	Product      string                            `json:"product,omitempty"`
	Version      string                            `json:"version,omitempty"`
	Database     string                            `json:"database,omitempty"`
	User         string                            `json:"user,omitempty"`
	Cluster      string                            `json:"cluster,omitempty"`
	Node         string                            `json:"node,omitempty"`
	Details      map[string]string                 `json:"details,omitempty"`
	Capabilities *dbconnection.BackendCapabilities `json:"capabilities,omitempty"`
	Message      string                            `json:"message,omitempty"`
}

// serveConnectionInfo probes one connection through the shared health seam, so
// the connection header and the dashboard share a single cache entry. `id` may
// be a uuid or a name, so the cache is keyed off the resolved row's ID.
func (h *connectionBrowserHandler) serveConnectionInfo(w http.ResponseWriter, r *http.Request, id string) {
	raw, err := lookupConnection(h.ctx, h.virtual, h.ctx.DB(), id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}

	result := probeConnectionHealth(probeOptions{
		Context:           r.Context(),
		ConnectionContext: h.ctx,
		Connection:        raw,
		Force:             r.URL.Query().Get("force") == "true",
	})
	if result.State == connectionHealthCredentials {
		http.Error(w, result.Detail, http.StatusUnprocessableEntity)
		return
	}
	writeJSON(w, connectionInfoFromHealth(result))
}

func cloneConnection(source *models.Connection) *models.Connection {
	clone := *source
	clone.Properties = maps.Clone(source.Properties)
	clone.Secrets = maps.Clone(source.Secrets)
	return &clone
}

func sanitizeConnectionError(err error, connections ...*models.Connection) string {
	if err == nil {
		return ""
	}
	message := err.Error()
	for _, connection := range connections {
		if connection == nil {
			continue
		}
		secrets := []string{connection.Password, connection.Certificate}
		for _, secret := range connection.Secrets {
			secrets = append(secrets, secret.ValueStatic)
		}
		for _, secret := range secrets {
			if strings.TrimSpace(secret) != "" {
				message = strings.ReplaceAll(message, secret, "redacted")
			}
		}
		if connection.URL != "" {
			message = strings.ReplaceAll(message, connection.URL, redactConnectionURL(connection.URL))
		}
		for key, value := range connection.Properties {
			if isSensitiveCredentialKey(key) && value != "" {
				message = strings.ReplaceAll(message, value, "redacted")
			}
		}
	}
	return message
}

func discoverServer(ctx context.Context, connectionContext dbcontext.Context, connection *models.Connection) serverInfo {
	var info serverInfo
	var err error
	switch connection.Type {
	case models.ConnectionTypePostgres, models.ConnectionTypeMySQL, models.ConnectionTypeSQLServer, models.ConnectionTypeClickHouse, models.ConnectionTypeSQLite:
		info, err = discoverSQLBackend(ctx, connectionContext, connection)
	case models.ConnectionTypeOpenSearch, models.ConnectionTypeElasticSearch:
		info, err = discoverOpenSearch(ctx, connectionContext, connection)
	case models.ConnectionTypeOpenTelemetry:
		var openTelemetry dbconnection.OpenTelemetry
		openTelemetry, err = dbconnection.NewOpenTelemetry(connection)
		if err == nil {
			var nested *models.Connection
			nested, err = openTelemetry.ResolveOpenSearch(connectionContext)
			if err == nil {
				info, err = discoverOpenSearch(ctx, connectionContext, nested)
			}
		}
	case models.ConnectionTypePrometheus:
		info, err = discoverPrometheus(ctx, connectionContext, connection)
	case models.ConnectionTypeJira:
		info, err = discoverJira(ctx, connectionContext, connection)
	case models.ConnectionTypeRedis:
		info, err = discoverRedis(ctx, connection)
	case models.ConnectionTypeKubernetes:
		info, err = discoverKubernetes(ctx, connectionContext, connection)
	default:
		return serverInfo{Status: "unavailable", Message: "Server version discovery is not available for this connection type"}
	}
	if err != nil {
		return serverInfo{Status: "error", Message: err.Error()}
	}
	info.Status = "available"
	return info
}

func discoverKubernetes(
	ctx context.Context,
	connectionContext dbcontext.Context,
	connection *models.Connection,
) (serverInfo, error) {
	config, err := (dbconnection.KubeconfigConnection{
		Kubeconfig:     &types.EnvVar{ValueStatic: connection.Certificate},
		KubeconfigPath: connection.Properties[dbcontext.KubeconfigProperty],
		Kubecontext:    connection.Properties[dbcontext.KubeContextProperty],
	}).RESTConfig(connectionContext)
	if err != nil {
		return serverInfo{}, fmt.Errorf("configure Kubernetes client: %w", err)
	}
	if config == nil {
		return serverInfo{}, fmt.Errorf("configure Kubernetes client: REST config is missing")
	}
	config.Timeout = connectionProbeTimeout
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return serverInfo{}, fmt.Errorf("get Kubernetes server version: %w", context.DeadlineExceeded)
		}
		if remaining < config.Timeout {
			config.Timeout = remaining
		}
	}
	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		return serverInfo{}, fmt.Errorf("create Kubernetes client: %w", err)
	}
	version, err := client.Discovery().ServerVersion()
	if err != nil {
		return serverInfo{}, fmt.Errorf("get Kubernetes server version: %w", err)
	}
	return serverInfo{
		Product: "Kubernetes",
		Version: version.GitVersion,
		Details: nonEmptyDetails(map[string]string{
			"major": version.Major, "minor": version.Minor,
			"goVersion": version.GoVersion, "platform": version.Platform,
		}),
	}, nil
}

func discoverSQLBackend(ctx context.Context, connectionContext dbcontext.Context, connection *models.Connection) (serverInfo, error) {
	var sqlConnection dbconnection.SQLConnection
	if err := sqlConnection.FromModel(*connection); err != nil {
		return serverInfo{}, err
	}
	client, err := sqlConnection.Client(connectionContext)
	if err != nil {
		return serverInfo{}, err
	}
	defer client.Close()

	capabilities, err := dbconnection.ProbeBackendCapabilities(connectionContext, client, connection.Type)
	if err != nil {
		return serverInfo{}, err
	}
	info := sqlBackendInfo(connection.Type, capabilities)
	var query string
	switch connection.Type {
	case models.ConnectionTypePostgres:
		query = `SELECT current_user`
	case models.ConnectionTypeMySQL:
		query = `SELECT CURRENT_USER()`
	case models.ConnectionTypeSQLServer:
		query = `SELECT SUSER_SNAME(), CAST(SERVERPROPERTY('Edition') AS nvarchar(128)), CAST(SERVERPROPERTY('ProductLevel') AS nvarchar(128))`
	case models.ConnectionTypeClickHouse:
		query = `SELECT currentUser()`
	case models.ConnectionTypeSQLite:
		return info, nil
	}

	row := client.QueryRowContext(ctx, query)
	if connection.Type == models.ConnectionTypeSQLServer {
		var edition, productLevel sql.NullString
		if err := row.Scan(&info.User, &edition, &productLevel); err != nil {
			return serverInfo{}, err
		}
		info.Details = nonEmptyDetails(map[string]string{"edition": edition.String, "productLevel": productLevel.String})
		return info, nil
	}
	if err := row.Scan(&info.User); err != nil {
		return serverInfo{}, err
	}
	return info, nil
}

func sqlBackendInfo(connectionType string, capabilities dbconnection.BackendCapabilities) serverInfo {
	return serverInfo{
		Product: sqlProductName(connectionType), Version: capabilities.Version, Database: capabilities.Database,
		Capabilities: &capabilities,
	}
}

func sqlProductName(connectionType string) string {
	switch connectionType {
	case models.ConnectionTypePostgres:
		return "PostgreSQL"
	case models.ConnectionTypeMySQL:
		return "MySQL"
	case models.ConnectionTypeSQLServer:
		return "SQL Server"
	case models.ConnectionTypeClickHouse:
		return "ClickHouse"
	case models.ConnectionTypeSQLite:
		return "SQLite"
	default:
		return connectionType
	}
}

func discoverOpenSearch(ctx context.Context, connectionContext dbcontext.Context, connection *models.Connection) (serverInfo, error) {
	var response struct {
		Name        string `json:"name"`
		ClusterName string `json:"cluster_name"`
		Version     struct {
			Distribution  string `json:"distribution"`
			Number        string `json:"number"`
			LuceneVersion string `json:"lucene_version"`
		} `json:"version"`
	}
	if err := getConnectionJSON(ctx, connectionContext, connection, "/", &response); err != nil {
		return serverInfo{}, err
	}
	product := "OpenSearch"
	if response.Version.Distribution != "" {
		product = response.Version.Distribution
	}
	return serverInfo{
		Product: product, Version: response.Version.Number, Cluster: response.ClusterName, Node: response.Name,
		Details: nonEmptyDetails(map[string]string{"luceneVersion": response.Version.LuceneVersion}),
	}, nil
}

func discoverPrometheus(ctx context.Context, connectionContext dbcontext.Context, connection *models.Connection) (serverInfo, error) {
	var response struct {
		Status string `json:"status"`
		Data   struct {
			Version   string `json:"version"`
			Revision  string `json:"revision"`
			Branch    string `json:"branch"`
			BuildDate string `json:"buildDate"`
			GoVersion string `json:"goVersion"`
		} `json:"data"`
	}
	buildErr := getConnectionJSON(ctx, connectionContext, connection, "/api/v1/status/buildinfo", &response)
	if buildErr == nil && (response.Status != "success" || response.Data.Version == "") {
		buildErr = fmt.Errorf("invalid Prometheus build information (status %q, version %q)", response.Status, response.Data.Version)
	}
	prometheus := serverInfo{
		Product: "Prometheus", Version: response.Data.Version,
		Details: nonEmptyDetails(map[string]string{
			"revision": response.Data.Revision, "branch": response.Data.Branch,
			"buildDate": response.Data.BuildDate, "goVersion": response.Data.GoVersion,
		}),
	}
	if buildErr == nil && len(prometheus.Details) != 0 {
		return prometheus, nil
	}
	// VictoriaMetrics advertises a compatibility version in Prometheus buildinfo.
	var config struct {
		Version string `json:"version"`
		License struct {
			Type string `json:"type"`
		} `json:"license"`
		VMAlert struct {
			Enabled *bool `json:"enabled"`
		} `json:"vmalert"`
	}
	probeErr := getConnectionJSON(ctx, connectionContext, connection, "/vmui/config.json", &config)
	if probeErr == nil && config.Version != "" && config.License.Type != "" && config.VMAlert.Enabled != nil {
		return serverInfo{Product: "VictoriaMetrics", Version: config.Version}, nil
	}
	if buildErr != nil {
		return serverInfo{}, errors.Join(buildErr, probeErr)
	}
	return prometheus, nil
}

func getConnectionJSON(ctx context.Context, connectionContext dbcontext.Context, connection *models.Connection, path string, target any) error {
	httpConnection, err := dbconnection.NewHTTPConnection(connectionContext, *connection)
	if err != nil {
		return err
	}
	client := &http.Client{Transport: httpConnection.TransportContext(connectionContext)}
	targetURL := strings.TrimRight(connection.URL, "/") + path
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return err
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("server metadata request returned %s", response.Status)
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(target); err != nil {
		return fmt.Errorf("decode server metadata: %w", err)
	}
	return nil
}

func discoverRedis(ctx context.Context, connection *models.Connection) (serverInfo, error) {
	option, err := valkey.ParseURL(connection.URL)
	if err != nil {
		return serverInfo{}, err
	}
	if connection.Username != "" {
		option.Username = connection.Username
	}
	if connection.Password != "" {
		option.Password = connection.Password
	}
	client, err := valkey.NewClient(option)
	if err != nil {
		return serverInfo{}, err
	}
	defer client.Close()
	result, err := client.Do(ctx, client.B().Info().Section("server").Build()).ToString()
	if err != nil {
		return serverInfo{}, err
	}
	values := parseRedisInfo(result)
	product := "Redis"
	version := values["redis_version"]
	if values["server_name"] != "" {
		product = values["server_name"]
	}
	if values["valkey_version"] != "" {
		product, version = "Valkey", values["valkey_version"]
	}
	return serverInfo{
		Product: product, Version: version,
		Details: nonEmptyDetails(map[string]string{
			"mode": values["redis_mode"], "os": values["os"], "architecture": values["arch_bits"],
		}),
	}, nil
}

func parseRedisInfo(value string) map[string]string {
	result := map[string]string{}
	for _, line := range strings.Split(value, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, found := strings.Cut(line, ":")
		if found {
			result[strings.TrimSpace(key)] = strings.TrimSpace(value)
		}
	}
	return result
}

func nonEmptyDetails(values map[string]string) map[string]string {
	for key, value := range values {
		if strings.TrimSpace(value) == "" {
			delete(values, key)
		}
	}
	if len(values) == 0 {
		return nil
	}
	return values
}
