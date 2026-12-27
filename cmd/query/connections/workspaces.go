package connections

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/query/schema"
	"github.com/flanksource/commons-db/types"
)

const (
	// workspaceProperty joins connections into one workspace by hand.
	workspaceProperty = "workspace"
	// stageProperty labels a workspace, e.g. "prod". It is never guessed from a
	// host name: a production server labelled as anything else is worse than one
	// with no label.
	stageProperty = "stage"
)

// Workspace is one thing connections reach — a database server, a search
// cluster, a Kubernetes cluster — with every connection that reaches it.
type Workspace struct {
	ID string `json:"id"`
	// Kind is the backend family: opensearch, sql_server, kubernetes, …
	Kind string `json:"kind"`
	// Icon is the runtime icon name of the kind.
	Icon string `json:"icon,omitempty"`
	// Host is the name shown: the host, its port when unusual, or the
	// Kubernetes context. An unresolved workspace shows its connection's name.
	Host  string `json:"host"`
	Stage string `json:"stage,omitempty"`
	// Tools are what the backend was found to have data for once ToolsDiscovered,
	// and until then everything its kind could offer.
	Tools           []string         `json:"tools"`
	ToolsDiscovered bool             `json:"toolsDiscovered"`
	Scopes          []WorkspaceScope `json:"scopes"`
	// Resolved is false while the address is held in a secret nobody has read,
	// so the connection cannot be matched with others yet.
	Resolved bool                  `json:"resolved"`
	Health   connectionHealthState `json:"health,omitempty"`
	// DiscoveredAt is when the backend was last asked, absent when it never was.
	DiscoveredAt *time.Time `json:"discoveredAt,omitempty"`
}

// WorkspaceScope is one connection into a workspace: the database, index or
// credentials it reads with.
type WorkspaceScope struct {
	ConnectionID string `json:"connectionId"`
	// Reference is the connection:// form a run is pointed at.
	Reference string `json:"reference"`
	Label     string `json:"label"`
	Type      string `json:"type"`
	Database  string `json:"database,omitempty"`
	Index     string `json:"index,omitempty"`
	// Problem says why the address could not be read.
	Problem string `json:"problem,omitempty"`
}

// undiscoveredTools need no data to be found first: they ask the server itself.
var undiscoveredTools = []string{"query", "metrics", "history"}

type workspaceKind struct {
	name  string
	tools []string
}

var (
	searchWorkspace = workspaceKind{"opensearch", []string{"logs", "traces", "query", "metrics", "history"}}
	workspaceKinds  = map[string]workspaceKind{
		models.ConnectionTypeOpenSearch:    searchWorkspace,
		models.ConnectionTypeElasticSearch: searchWorkspace,
		models.ConnectionTypeOpenTelemetry: searchWorkspace,
		models.ConnectionTypeKubernetes:    {"kubernetes", []string{"logs", "query", "events"}},
		models.ConnectionTypeSQLServer:     {"sql_server", []string{"query", "activity", "metrics", "history"}},
		models.ConnectionTypePostgres:      {"postgres", []string{"query", "metrics", "history"}},
		models.ConnectionTypeMySQL:         {"mysql", []string{"query"}},
		models.ConnectionTypeSQLite:        {"sqlite", []string{"query"}},
		models.ConnectionTypeClickHouse:    {"clickhouse", []string{"query"}},
		models.ConnectionTypePrometheus:    {"prometheus", []string{"query"}},
		models.ConnectionTypeRedis:         {"redis", []string{"query"}},
	}
)

var workspaceTools = func() map[string][]string {
	tools := map[string][]string{}
	for _, kind := range workspaceKinds {
		tools[kind.name] = kind.tools
	}
	return tools
}()

// workspaceAddress is where a connection leads. Two connections of a kind share
// a workspace exactly when their keys are equal.
type workspaceAddress struct{ key, host string }

// propertyTemplate is the $(properties.name) form a connection URL refers to its
// own properties with.
var propertyTemplate = regexp.MustCompile(`\$\(\.?properties\.([\w-]+)\)`)

// workloadSchemes address a workload inside a cluster. They are identified by
// the workload rather than expanded, because expanding one asks the cluster and
// a portforward:// opens a tunnel.
var workloadSchemes = []string{"svc", "ip", "proxy", "host", "portforward"}

type buildWorkspacesOptions struct {
	Connections []*models.Connection
	// Known is what was discovered about connections, by id.
	Known map[string]workspaceDiscovery
	// Problems are the reasons addresses could not be read, by connection id.
	Problems map[string]string
}

// buildWorkspaces groups connections by what they reach, ordered by host.
// Connections of a kind with no workspace, such as http, are left out.
func buildWorkspaces(options buildWorkspacesOptions) []Workspace {
	byKey := map[string]*Workspace{}
	var order []*Workspace
	for _, connection := range options.Connections {
		kind, ok := workspaceKinds[connection.Type]
		if !ok {
			continue
		}
		address, resolved := discoveredAddress(backendConnection(connection, options.Connections), options.Known)
		key := "connection|" + connection.ID.String()
		if resolved {
			key = address.key
		}
		if named := strings.TrimSpace(connection.Properties[workspaceProperty]); named != "" {
			key = "named|" + named
		}
		key = kind.name + "|" + key

		workspace := byKey[key]
		if workspace == nil {
			sum := sha256.Sum256([]byte(key))
			workspace = &Workspace{
				ID: hex.EncodeToString(sum[:6]), Kind: kind.name, Icon: schema.ConnectionTypeIcon(kind.name), Host: connection.Name, Tools: kind.tools,
			}
			byKey[key] = workspace
			order = append(order, workspace)
		}
		if resolved && !workspace.Resolved {
			workspace.Host, workspace.Resolved = address.host, true
		}
		workspace.Stage = cmp.Or(workspace.Stage, strings.TrimSpace(connection.Properties[stageProperty]))
		workspace.discovered(options.Known[connection.ID.String()], address.key)
		workspace.Health = betterHealth(workspace.Health, connection)
		workspace.Scopes = append(workspace.Scopes, workspaceScope(connection, options.Problems))
	}

	workspaces := make([]Workspace, len(order))
	for index, workspace := range order {
		slices.SortStableFunc(workspace.Scopes, func(a, b WorkspaceScope) int { return strings.Compare(a.Label, b.Label) })
		workspaces[index] = *workspace
	}
	slices.SortStableFunc(workspaces, func(a, b Workspace) int {
		return cmp.Or(strings.Compare(strings.ToLower(a.Host), strings.ToLower(b.Host)), strings.Compare(a.Kind, b.Kind))
	})
	return workspaces
}

// discovered folds in what one connection learned about the shared backend at
// address. Each connection sees only the indexes it is allowed to, so the
// workspace has what any of them found.
func (w *Workspace) discovered(discovery workspaceDiscovery, address string) {
	at := discovery.AddressAt
	if tools, ok := discovery.toolsAt(address); ok {
		if discovery.ToolsAt.After(at) {
			at = discovery.ToolsAt
		}
		found := slices.Concat(tools, undiscoveredTools)
		if w.ToolsDiscovered {
			found = append(found, w.Tools...)
		}
		w.ToolsDiscovered = true
		w.Tools = slices.DeleteFunc(slices.Clone(workspaceTools[w.Kind]), func(tool string) bool { return !slices.Contains(found, tool) })
	}
	if !at.IsZero() && (w.DiscoveredAt == nil || at.After(*w.DiscoveredAt)) {
		w.DiscoveredAt = &at
	}
}

func workspaceScope(connection *models.Connection, problems map[string]string) WorkspaceScope {
	reference := connection.Name
	if connection.Namespace != "" {
		reference = connection.Namespace + "/" + connection.Name
	}
	return WorkspaceScope{
		ConnectionID: connection.ID.String(), Reference: "connection://" + reference, Type: connection.Type,
		Label:    cmp.Or(connection.Namespace, connection.Name),
		Database: literalOrEmpty(connection.Properties["database"]),
		Index:    literalOrEmpty(connection.Properties["index"]),
		Problem:  problems[connection.ID.String()],
	}
}

// betterHealth keeps the most useful cached answer: a server one connection
// reaches is up, whatever another connection's credentials say.
func betterHealth(current connectionHealthState, connection *models.Connection) connectionHealthState {
	cached, ok := cachedConnectionHealth(connection.ID.String(), connection.UpdatedAt)
	if !ok || current == connectionHealthHealthy {
		return current
	}
	if current == "" || cached.State == connectionHealthHealthy {
		return cached.State
	}
	return current
}

// backendConnection is the connection whose address counts: the one an
// opentelemetry connection wraps, else the connection itself.
func backendConnection(connection *models.Connection, all []*models.Connection) *models.Connection {
	if connection.Type != models.ConnectionTypeOpenTelemetry {
		return connection
	}
	named := strings.TrimSpace(cmp.Or(connection.Properties["connection"], connection.URL))
	if index := slices.IndexFunc(all, func(candidate *models.Connection) bool {
		return candidate.Type != models.ConnectionTypeOpenTelemetry && strings.EqualFold(candidate.ID.String(), named)
	}); index >= 0 {
		return all[index]
	}
	reference, ok := strings.CutPrefix(named, "connection://")
	if !ok {
		return connection
	}
	namespace, name, namespaced := strings.Cut(reference, "/")
	if !namespaced {
		namespace, name = "", reference
	}
	var match *models.Connection
	for _, candidate := range all {
		if candidate.Name != name || candidate.Type == models.ConnectionTypeOpenTelemetry {
			continue
		}
		if candidate.Namespace == namespace {
			return candidate
		}
		if !namespaced && match == nil {
			match = candidate
		}
	}
	if match != nil {
		return match
	}
	return connection
}

// staticAddress reads a connection's address from what is stored on it, and
// reports false when part of it lives in a secret.
func staticAddress(connection *models.Connection) (workspaceAddress, bool) {
	return addressWith(connection, func(value string) (string, error) {
		if !isLiteral(value) {
			return "", errAddressHeldElsewhere
		}
		return value, nil
	})
}

// readAddress is staticAddress with secrets read. It reads the URL and the
// properties the address is made of and nothing else, so listing servers never
// pulls their passwords.
func readAddress(ctx dbcontext.Context, connection *models.Connection) (workspaceAddress, error) {
	ctx, err := ctx.WithConnectionKubernetes(connection)
	if err != nil {
		return workspaceAddress{}, err
	}
	var readErr error
	address, ok := addressWith(connection, func(value string) (string, error) {
		read, err := dbcontext.GetEnvStringFromCache(ctx, value, connection.Namespace)
		if err != nil {
			readErr = err
		}
		return read, err
	})
	if readErr != nil {
		return workspaceAddress{}, readErr
	}
	if !ok {
		return workspaceAddress{}, errNoAddress
	}
	return address, nil
}

type addressError string

func (e addressError) Error() string { return string(e) }

const (
	errAddressHeldElsewhere = addressError("the address is held in a secret")
	errNoAddress            = addressError("the connection names no host")
)

func addressWith(connection *models.Connection, read func(string) (string, error)) (workspaceAddress, bool) {
	kubecontext := connection.Properties[dbcontext.KubeContextProperty]
	if connection.Type == models.ConnectionTypeKubernetes {
		return workspaceAddress{key: clusterKey(connection), host: kubecontext}, kubecontext != ""
	}
	raw, err := addressURL(connection, read)
	if err != nil || raw == "" {
		return workspaceAddress{}, false
	}
	if connection.Type == models.ConnectionTypeSQLite {
		path, _, _ := strings.Cut(strings.TrimPrefix(raw, "file:"), "?")
		return workspaceAddress{key: path, host: path}, true
	}
	if parsed, err := url.Parse(raw); err == nil && slices.Contains(workloadSchemes, parsed.Scheme) {
		return workloadAddress(parsed, connection)
	}
	hostPort, scheme, ok := dialTarget(raw, connection.Type)
	if !ok || strings.ContainsAny(hostPort, "$({") {
		return workspaceAddress{}, false
	}
	hostPort = strings.ToLower(hostPort)
	host, port, err := net.SplitHostPort(hostPort)
	if err != nil {
		host, port = hostPort, ""
	}
	address := workspaceAddress{key: hostPort, host: hostPort}
	if port == cmp.Or(defaultPort(scheme), defaultPort(connection.Type)) {
		address.host = host
	}
	if connection.Type == models.ConnectionTypeSQLServer {
		if instance := sqlServerInstance(raw); instance != "" {
			address = workspaceAddress{key: host + `\` + instance, host: host + `\` + instance}
		}
	}
	// A loopback address is this machine or a tunnel to somewhere else, and two
	// tunnels on one port lead to different servers at different times.
	if ip := net.ParseIP(host); host == "localhost" || ip != nil && ip.IsLoopback() {
		address.key = strings.Join([]string{address.key, clusterKey(connection), connection.Namespace}, "|")
		if address.host == host {
			address.host = hostPort
		}
	}
	return address, true
}

// addressURL is the connection's URL with its property templates filled in, or
// its host property when it has no URL.
func addressURL(connection *models.Connection, read func(string) (string, error)) (string, error) {
	raw, err := read(strings.TrimSpace(connection.URL))
	if err != nil {
		return "", err
	}
	if raw == "" {
		host, err := read(connection.Properties["host"])
		if err != nil || host == "" {
			return "", err
		}
		port, err := read(connection.Properties["port"])
		if err != nil {
			return "", err
		}
		if port != "" {
			host = net.JoinHostPort(host, port)
		}
		return connection.Type + "://" + host, nil
	}
	for _, match := range propertyTemplate.FindAllStringSubmatch(raw, -1) {
		// A credential in the URL is not part of where it leads.
		value := "x"
		if name := match[1]; !isCredentialProperty(name) {
			if value, err = read(connection.Properties[name]); err != nil {
				return "", err
			}
		}
		raw = strings.Replace(raw, match[0], strings.TrimSpace(value), 1)
	}
	return strings.TrimSpace(raw), nil
}

func isCredentialProperty(name string) bool {
	return strings.EqualFold(name, "username") || isPasswordCredentialKey(name)
}

// clusterKey tells the clusters of two connections apart: the same context name
// in two kubeconfigs is two clusters.
func clusterKey(connection *models.Connection) string {
	key := connection.Properties[dbcontext.KubeContextProperty]
	config := connection.Properties[dbcontext.KubeconfigProperty]
	if connection.Type == models.ConnectionTypeKubernetes {
		config = cmp.Or(config, connection.Certificate)
	}
	if config == "" {
		return key
	}
	sum := sha256.Sum256([]byte(config))
	return key + "@" + hex.EncodeToString(sum[:6])
}

// sqlServerInstance is the named instance a SQL Server address asks for, in
// lower case. The driver looks its port up, unless the address gives one.
func sqlServerInstance(raw string) string {
	if parsed, err := url.Parse(raw); err == nil && parsed.Host != "" {
		if parsed.Port() != "" {
			return ""
		}
		return strings.ToLower(strings.Trim(parsed.Path, "/"))
	}
	_, instance, port := parseKeyValueDSN(raw)
	if port != "" {
		return ""
	}
	return strings.ToLower(instance)
}

// workloadAddress is the workload a URL names, or, for the schemes that can
// reach one without a name, the label selector that picks its pods.
func workloadAddress(parsed *url.URL, connection *models.Connection) (workspaceAddress, bool) {
	query := parsed.Query()
	name, namespace, _ := strings.Cut(strings.ToLower(parsed.Hostname()), ".")
	// Every scheme reaches a service unless it says otherwise.
	kind, selector := cmp.Or(strings.ToLower(query.Get("kind")), "service"), query.Get("selector")
	if name == "" && (selector == "" || parsed.Scheme != "portforward" && parsed.Scheme != "proxy") {
		return workspaceAddress{}, false
	}
	within := ""
	if namespace = cmp.Or(namespace, connection.Namespace); namespace != "" {
		within = "." + namespace
	}
	standard := defaultPort(connection.Type)
	port := cmp.Or(parsed.Port(), query.Get("port"), standard)
	address := workspaceAddress{key: strings.Join([]string{"workload", clusterKey(connection), name + within, port}, "|"), host: cmp.Or(name, selector) + within}
	if kind != "service" || selector != "" {
		address.key = strings.Join([]string{address.key, kind, selector}, "|")
	}
	if port != standard {
		address.host = net.JoinHostPort(address.host, port)
	}
	return address, true
}

func isLiteral(value string) bool {
	var env types.EnvVar
	return env.Scan(value) == nil && env.ValueFrom == nil
}

func literalOrEmpty(value string) string {
	if !isLiteral(value) {
		return ""
	}
	return value
}
