package connections

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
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
	workspaceCachePrefix = "connections:workspace:v2:"
	workspaceCacheTTL    = 24 * time.Hour
)

// workspaceDiscovery is what asking a connection's backend taught: the address
// a secret held, and the tools the backend has data for. It carries no
// credential. Its times are when the discovery that learned it started.
type workspaceDiscovery struct {
	Key       string    `json:"key,omitempty"`
	Host      string    `json:"host,omitempty"`
	AddressAt time.Time `json:"addressAt,omitzero"`
	// Tools were found at the address ToolsKey, which is empty until the backend
	// answered: a cluster holding neither logs nor traces is an answer, not a gap.
	Tools    []string  `json:"tools,omitempty"`
	ToolsKey string    `json:"toolsKey,omitempty"`
	ToolsAt  time.Time `json:"toolsAt,omitzero"`
}

// toolsAt are the tools found at address. What was found where a connection
// used to lead says nothing about where it leads now.
func (d workspaceDiscovery) toolsAt(address string) ([]string, bool) {
	return d.Tools, d.ToolsKey != "" && d.ToolsKey == address
}

// with adds what was learned, except where d is from a later discovery.
func (d workspaceDiscovery) with(learned workspaceDiscovery) workspaceDiscovery {
	if learned.Key != "" && !learned.AddressAt.Before(d.AddressAt) {
		d.Key, d.Host, d.AddressAt = learned.Key, learned.Host, learned.AddressAt
	}
	if learned.ToolsKey != "" && !learned.ToolsAt.Before(d.ToolsAt) {
		d.Tools, d.ToolsKey, d.ToolsAt = learned.Tools, learned.ToolsKey, learned.ToolsAt
	}
	return d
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
	// remembering is held while an entry is read, added to and written back.
	remembering sync.Mutex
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

// remember adds what was learned to the entry under key, which another discovery
// may have written since, and returns the entry.
func (d *workspaceDiscoverer) remember(ctx context.Context, key string, learned workspaceDiscovery) (workspaceDiscovery, error) {
	d.remembering.Lock()
	defer d.remembering.Unlock()
	var discovery workspaceDiscovery
	stored, err := d.store.Get(ctx, key)
	if err == nil {
		err = json.Unmarshal(stored, &discovery)
	} else if errors.Is(err, cache.ErrKeyNotFound) {
		err = nil
	}
	if err != nil {
		return discovery, err
	}
	discovery = discovery.with(learned)
	encoded, err := json.Marshal(discovery)
	if err != nil {
		return discovery, err
	}
	ttl := d.ctx.Properties().Duration("connections.workspaces.cache.ttl", workspaceCacheTTL)
	return discovery, d.store.Set(ctx, key, encoded, ttl)
}

// discover reads the targets' addresses, then asks each distinct cluster which
// tools it has data for. It returns what is known afterwards, and why a
// connection could not be read by id; one failure never stops the others.
func (d *workspaceDiscoverer) discover(ctx context.Context, request discoverRequest) (map[string]workspaceDiscovery, map[string]string, error) {
	started := time.Now().UTC()
	known, err := d.known(ctx, request.All)
	if err != nil {
		return nil, nil, err
	}
	run := &discoveryRun{discoverer: d, started: started, all: request.All, known: known, problems: map[string]string{}}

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

	clusters := run.targetedClusters(request)
	if err := run.each(len(clusters), func(index int) error { return run.detectTools(ctx, clusters[index], request.Refresh) }); err != nil {
		return nil, nil, err
	}
	return run.known, run.problems, nil
}

type discoveryRun struct {
	discoverer *workspaceDiscoverer
	started    time.Time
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

func (r *discoveryRun) update(ctx context.Context, connection *models.Connection, learned workspaceDiscovery) error {
	discovery, err := r.discoverer.remember(ctx, discoveryCacheKey(connection, r.all), learned)
	if err != nil {
		return fmt.Errorf("remember workspace of connection %q: %w", connection.Name, err)
	}
	r.lock.Lock()
	defer r.lock.Unlock()
	r.known[connection.ID.String()] = discovery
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
	return r.update(ctx, connection, workspaceDiscovery{Key: address.key, Host: address.host, AddressAt: r.started})
}

// searchCluster is a search cluster with every connection that reaches it.
type searchCluster struct {
	key     string
	members []*models.Connection
}

// targetedClusters lists the targets' search clusters, the targets first among
// the members of each.
func (r *discoveryRun) targetedClusters(request discoverRequest) []searchCluster {
	members := map[string][]*models.Connection{}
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
	}
	clusters := make([]searchCluster, len(order))
	for index, key := range order {
		clusters[index] = searchCluster{key: key, members: members[key]}
	}
	return clusters
}

// detectTools asks one cluster through the connections that have not answered
// yet, until every tool was found: each connection sees only the indexes it is
// allowed to, so one that found nothing does not speak for the others.
func (r *discoveryRun) detectTools(ctx context.Context, cluster searchCluster, refresh bool) error {
	unasked, found := cluster.members, []string(nil)
	if !refresh {
		unasked, found = r.unanswered(cluster)
	}
	answered := len(unasked) < len(cluster.members)
	var failure error
	for _, connection := range unasked {
		if ctx.Err() != nil || hasEverySearchTool(found) {
			break
		}
		tools, err := r.discoverer.detect(ctx, connection, refresh)
		if err != nil {
			failure = cmp.Or(failure, err)
			continue
		}
		answered, found = true, append(found, tools...)
		if err := r.update(ctx, connection, workspaceDiscovery{Tools: tools, ToolsKey: cluster.key, ToolsAt: r.started}); err != nil {
			return err
		}
	}
	if !answered {
		r.fail(cluster.members[0], cmp.Or(failure, ctx.Err()))
	}
	return nil
}

// unanswered splits a cluster's members into those that never said what it
// holds, and what the others found.
func (r *discoveryRun) unanswered(cluster searchCluster) (unasked []*models.Connection, found []string) {
	r.lock.Lock()
	defer r.lock.Unlock()
	for _, connection := range cluster.members {
		if tools, ok := r.known[connection.ID.String()].toolsAt(cluster.key); ok {
			found = append(found, tools...)
		} else {
			unasked = append(unasked, connection)
		}
	}
	return unasked, found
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

// searchToolSignals are the tools a search cluster may have no data for.
var searchToolSignals = []struct{ name, signal string }{
	{"logs", opensearchinspect.SignalLogs}, {"traces", opensearchinspect.SignalTraces},
}

func hasEverySearchTool(found []string) bool {
	for _, tool := range searchToolSignals {
		if !slices.Contains(found, tool.name) {
			return false
		}
	}
	return true
}

// searchTools are the tools a search cluster has an index for. It fails when it
// found none for a tool but did not get to see every index. Its errors name no
// credential the connection's references resolve to.
func (h *connectionBrowserHandler) searchTools(ctx context.Context, connection *models.Connection, refresh bool) ([]string, error) {
	resolved, err := dbcontext.HydrateConnection(h.ctx.Wrap(ctx), cloneConnection(connection))
	if err != nil {
		return nil, errors.New(sanitizeConnectionError(err, connection))
	}
	formats, err := h.detectFormats(ctx, resolved, refresh)
	if err != nil {
		return nil, errors.New(sanitizeConnectionError(err, resolved))
	}
	var tools []string
	for _, tool := range searchToolSignals {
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
