package connections

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"iter"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/flanksource/clicky/cache"
	dbcontext "github.com/flanksource/commons-db/context"
	opensearchinspect "github.com/flanksource/commons-db/inspect/opensearch"
	"github.com/flanksource/commons-db/models"
	"golang.org/x/sync/errgroup"
)

const (
	workspaceCachePrefix = "connections:workspace:v1:"
	workspaceCacheTTL    = 24 * time.Hour
)

// workspaceDiscovery is what asking a connection's backend taught: the address
// a secret held, and the tools the backend has data for. It carries no
// credential.
type workspaceDiscovery struct {
	Key  string `json:"key,omitempty"`
	Host string `json:"host,omitempty"`
	// Tools is meaningful only when ToolsKnown: a cluster holding neither logs
	// nor traces is an answer, not a gap.
	Tools        []string  `json:"tools,omitempty"`
	ToolsKnown   bool      `json:"toolsKnown,omitempty"`
	DiscoveredAt time.Time `json:"discoveredAt"`
}

// toolDetector lists the tools a connection's backend holds data for.
// With refresh it asks the backend again rather than answer from memory.
type toolDetector func(ctx context.Context, connection *models.Connection, refresh bool) ([]string, error)

// workspaceDiscoverer finds out what connections do not say about themselves
// and remembers it in Store until TTL or until the connection changes.
type workspaceDiscoverer struct {
	ctx    dbcontext.Context
	store  cache.Store
	detect toolDetector
}

type discoverRequest struct {
	All, Targets []*models.Connection
	// Refresh asks again for what is already known.
	Refresh bool
}

// discoveryCacheKey changes whenever the connection's address could have, so an
// edited connection misses rather than answering for its old server. A file
// backed connection has no reliable update time, hence the fingerprint. The
// connection it wraps, if any, is among all.
func discoveryCacheKey(connection *models.Connection, all []*models.Connection) string {
	parts := []string{
		connection.Type, connection.Namespace, redactConnectionURL(connection.URL),
		connection.UpdatedAt.UTC().Format(time.RFC3339Nano),
	}
	names := []string{"host", "port", "index", "connection", dbcontext.KubeContextProperty, dbcontext.KubeconfigProperty}
	for _, match := range propertyTemplate.FindAllStringSubmatch(connection.URL, -1) {
		if !isCredentialProperty(match[1]) {
			names = append(names, match[1])
		}
	}
	for _, name := range names {
		parts = append(parts, name+"="+connection.Properties[name])
	}
	if backend := backendConnection(connection, all); backend != connection {
		parts = append(parts, discoveryCacheKey(backend, all))
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return workspaceCachePrefix + connection.ID.String() + ":" + hex.EncodeToString(sum[:8])
}

// known returns every remembered discovery by connection id.
func (d *workspaceDiscoverer) known(ctx context.Context, connections []*models.Connection) (map[string]workspaceDiscovery, error) {
	ids := make(map[string]string, len(connections))
	for _, connection := range connections {
		if _, ok := workspaceKinds[connection.Type]; ok {
			ids[discoveryCacheKey(connection, connections)] = connection.ID.String()
		}
	}
	found := map[string]workspaceDiscovery{}
	var keys iter.Seq[string] = func(yield func(string) bool) {
		for key := range ids {
			if !yield(key) {
				return
			}
		}
	}
	for entry, err := range d.store.MGet(ctx, keys) {
		if err != nil {
			return nil, fmt.Errorf("read discovered workspaces: %w", err)
		}
		if !entry.Found {
			continue
		}
		var discovery workspaceDiscovery
		if err := json.Unmarshal(entry.Value, &discovery); err != nil {
			return nil, fmt.Errorf("decode discovered workspace %s: %w", entry.Key, err)
		}
		found[ids[entry.Key]] = discovery
	}
	return found, nil
}

func (d *workspaceDiscoverer) remember(ctx context.Context, connection *models.Connection, all []*models.Connection, discovery workspaceDiscovery) error {
	encoded, err := json.Marshal(discovery)
	if err != nil {
		return err
	}
	ttl := d.ctx.Properties().Duration("connections.workspaces.cache.ttl", workspaceCacheTTL)
	return d.store.Set(ctx, discoveryCacheKey(connection, all), encoded, ttl)
}

// discover reads the targets' addresses, then asks each distinct cluster once
// which tools it has data for. It returns what is known afterwards, and why a
// connection could not be read by id; one failure never stops the others.
func (d *workspaceDiscoverer) discover(ctx context.Context, request discoverRequest) (map[string]workspaceDiscovery, map[string]string, error) {
	known, err := d.known(ctx, request.All)
	if err != nil {
		return nil, nil, err
	}
	run := &discoveryRun{discoverer: d, all: request.All, known: known, problems: map[string]string{}}

	var backends []*models.Connection
	for _, target := range request.Targets {
		backend := backendConnection(target, request.All)
		if _, static := staticAddress(backend); static || slices.Contains(backends, backend) {
			continue
		}
		if known[backend.ID.String()].Key == "" || request.Refresh {
			backends = append(backends, backend)
		}
	}
	if err := run.each(len(backends), func(index int) error { return run.readAddress(ctx, backends[index], request.Refresh) }); err != nil {
		return nil, nil, err
	}

	clusters := run.clustersToDetect(request)
	if err := run.each(len(clusters), func(index int) error { return run.detectTools(ctx, clusters[index], request.Refresh) }); err != nil {
		return nil, nil, err
	}
	return run.known, run.problems, nil
}

type discoveryRun struct {
	discoverer *workspaceDiscoverer
	all        []*models.Connection
	lock       sync.Mutex
	known      map[string]workspaceDiscovery
	problems   map[string]string
}

// each runs work over a batch. Only a failure to remember is an error: a
// backend that does not answer is reported as that connection's problem.
func (r *discoveryRun) each(count int, work func(int) error) error {
	var group errgroup.Group
	group.SetLimit(connectionProbeConcurrency)
	for index := range count {
		group.Go(func() error { return work(index) })
	}
	return group.Wait()
}

func (r *discoveryRun) update(ctx context.Context, connection *models.Connection, change func(*workspaceDiscovery)) error {
	r.lock.Lock()
	discovery := r.known[connection.ID.String()]
	change(&discovery)
	discovery.DiscoveredAt = time.Now().UTC()
	r.known[connection.ID.String()] = discovery
	r.lock.Unlock()
	if err := r.discoverer.remember(ctx, connection, r.all, discovery); err != nil {
		return fmt.Errorf("remember workspace of connection %q: %w", connection.Name, err)
	}
	return nil
}

func (r *discoveryRun) fail(connection *models.Connection, err error) {
	r.lock.Lock()
	defer r.lock.Unlock()
	r.problems[connection.ID.String()] = sanitizeConnectionError(err, connection)
}

func (r *discoveryRun) readAddress(ctx context.Context, connection *models.Connection, refresh bool) error {
	requestContext := r.discoverer.ctx.Wrap(ctx)
	if refresh {
		if err := dbcontext.InvalidateConnectionSecrets(requestContext, connection); err != nil {
			r.fail(connection, err)
			return nil
		}
	}
	address, err := readAddress(requestContext, connection)
	if err != nil {
		r.fail(connection, err)
		return nil
	}
	return r.update(ctx, connection, func(discovery *workspaceDiscovery) {
		discovery.Key, discovery.Host = address.key, address.host
	})
}

// clustersToDetect lists the targets' search clusters whose tools are unknown,
// each as every connection that reaches it, targets first.
func (r *discoveryRun) clustersToDetect(request discoverRequest) [][]*models.Connection {
	members := map[string][]*models.Connection{}
	detected := map[string]bool{}
	var order []string
	for index, connection := range slices.Concat(request.Targets, request.All) {
		if workspaceKinds[connection.Type].name != searchWorkspace.name {
			continue
		}
		address, ok := discoveredAddress(backendConnection(connection, request.All), r.known)
		if !ok {
			continue
		}
		if index < len(request.Targets) && !slices.Contains(order, address.key) {
			order = append(order, address.key)
		}
		if !slices.Contains(members[address.key], connection) {
			members[address.key] = append(members[address.key], connection)
		}
		detected[address.key] = detected[address.key] || r.known[connection.ID.String()].ToolsKnown
	}
	var clusters [][]*models.Connection
	for _, key := range order {
		if request.Refresh || !detected[key] {
			clusters = append(clusters, members[key])
		}
	}
	return clusters
}

// detectTools asks one cluster through the first of its connections that is
// allowed to answer.
func (r *discoveryRun) detectTools(ctx context.Context, cluster []*models.Connection, refresh bool) error {
	var failure error
	for _, connection := range cluster {
		tools, err := r.discoverer.detect(ctx, connection, refresh)
		if err != nil {
			if failure == nil {
				failure = err
			}
			continue
		}
		return r.update(ctx, connection, func(discovery *workspaceDiscovery) {
			discovery.Tools, discovery.ToolsKnown = tools, true
		})
	}
	r.fail(cluster[0], failure)
	return nil
}

// discoveredAddress is where a connection leads: what it says, else what was
// read before.
func discoveredAddress(connection *models.Connection, known map[string]workspaceDiscovery) (workspaceAddress, bool) {
	if address, ok := staticAddress(connection); ok {
		return address, true
	}
	discovery := known[connection.ID.String()]
	return workspaceAddress{key: discovery.Key, host: discovery.Host}, discovery.Key != ""
}

// searchTools are the tools a search cluster has an index for. It fails when it
// found none for a tool but did not get to see every index.
func (h *connectionBrowserHandler) searchTools(ctx context.Context, connection *models.Connection, refresh bool) ([]string, error) {
	formats, err := h.detectFormats(ctx, connection, refresh)
	if err != nil {
		return nil, err
	}
	var tools []string
	for _, tool := range []struct{ name, signal string }{
		{"logs", opensearchinspect.SignalLogs}, {"traces", opensearchinspect.SignalTraces},
	} {
		if slices.ContainsFunc(formats.Formats, func(format browserFormat) bool {
			return format.Signal == tool.signal && format.Problem == ""
		}) {
			tools = append(tools, tool.name)
		} else if formats.Truncated {
			return nil, fmt.Errorf("no %s found, but not every index was checked: %s", tool.name, formats.TruncateReason)
		}
	}
	return tools, nil
}
