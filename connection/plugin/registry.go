package plugin

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/flanksource/commons-db/connection/crd"
	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
)

// maxPages bounds a plugin whose list never ends.
const maxPages = 1000

type Options struct {
	// Binaries are the plugins to use, normally Discover(DefaultSearchPath()).
	Binaries []Binary
	// Host names this program to its plugins.
	Host string
	// Idle is how long an unused plugin keeps running; 0 is five minutes.
	Idle time.Duration
	// Timeout bounds each request; 0 is one minute.
	Timeout time.Duration
}

// Registry is the connection types a host's plugins add. It starts a plugin
// when it is first asked something of its type, and is safe for concurrent
// use. A nil Registry has no plugins, as a host that turns them off does.
type Registry struct {
	binaries []Binary
	clients  map[string]*client

	// life is held for reading while a lease may be granted, so Close sees all.
	life   sync.RWMutex
	closed bool

	mu     sync.Mutex
	leases map[leaseKey]struct{}
}

// granting begins an operation that may be granted a lease; the caller defers done.
func (r *Registry) granting() (done func(), err error) {
	if r == nil {
		return func() {}, nil // with no plugins, the operation itself says so
	}
	r.life.RLock()
	if r.closed {
		r.life.RUnlock()
		return nil, errors.New("the connection plugins have been stopped")
	}
	return r.life.RUnlock, nil
}

type leaseKey struct{ typ, id string }

func Open(options Options) *Registry {
	registry := &Registry{binaries: slices.Clone(options.Binaries), clients: map[string]*client{}, leases: map[leaseKey]struct{}{}}
	for _, binary := range options.Binaries {
		if binary.Problem == "" {
			registry.clients[binary.Type] = newClient(binary, options)
		}
	}
	return registry
}

// Binaries are the plugins found, including those with a Problem.
func (r *Registry) Binaries() []Binary {
	if r == nil {
		return nil
	}
	return slices.Clone(r.binaries)
}

// Types are the connection types the plugins add.
func (r *Registry) Types() []string {
	if r == nil {
		return nil
	}
	return slices.Sorted(maps.Keys(r.clients))
}

// Owns reports whether reference is of a type a plugin adds.
func (r *Registry) Owns(reference string) (Reference, bool) {
	parsed, ok := ParseReference(reference)
	return parsed, ok && slices.Contains(r.Types(), parsed.Type)
}

// Info is what the plugin for typ says of it.
func (r *Registry) Info(ctx context.Context, typ string) (Info, error) {
	client, err := r.client(typ)
	if err != nil {
		return Info{}, err
	}
	return client.describe(ctx)
}

// List is every connection of typ that request keeps.
func (r *Registry) List(ctx context.Context, typ string, request ListRequest) ([]Entry, error) {
	client, err := r.client(typ)
	if err != nil {
		return nil, err
	}
	var entries []Entry
	for range maxPages {
		var page ListResponse
		if err := client.Call(ctx, MethodList, request, &page); err != nil {
			return nil, err
		}
		entries = append(entries, page.Items...)
		if page.Next == "" {
			return entries, nil
		}
		request.Cursor = page.Next
	}
	return nil, fmt.Errorf("%s: its list has more than %d pages", client.Binary().Path, maxPages)
}

// Describe is the connection reference names, without its credentials.
func (r *Registry) Describe(ctx context.Context, reference Reference) (Entry, error) {
	var entry Entry
	err := r.call(ctx, reference.Type, MethodDescribe, ReferenceRequest{Ref: reference.String()}, &entry)
	return entry, err
}

// Resolve is the connection reference names, with its credentials. A lease on
// it is released by Close.
func (r *Registry) Resolve(ctx context.Context, reference Reference) (*models.Connection, error) {
	done, err := r.granting()
	if err != nil {
		return nil, err
	}
	defer done()
	var resolved Resolved
	if err := r.call(ctx, reference.Type, MethodResolve, ReferenceRequest{Ref: reference.String()}, &resolved); err != nil {
		return nil, err
	}
	r.track(reference.Type, resolved.Lease)
	connection, err := model(reference, resolved)
	if err != nil {
		return nil, r.refuse(ctx, reference.Type, resolved.Lease, err)
	}
	return connection, nil
}

// Request mints a short-lived credential. The caller releases its lease; one
// it does not is released by Close.
func (r *Registry) Request(ctx context.Context, request CredentialRequest) (*models.Connection, *Lease, error) {
	reference, ok := ParseReference(request.Ref)
	if !ok {
		return nil, nil, fmt.Errorf("%q is not a connection://<type>/<name>[/<child>] reference", request.Ref)
	}
	done, err := r.granting()
	if err != nil {
		return nil, nil, err
	}
	defer done()
	if err := r.requires(ctx, reference.Type, CapabilityTemporary); err != nil {
		return nil, nil, err
	}
	var resolved Resolved
	if err := r.call(ctx, reference.Type, MethodRequest, request, &resolved); err != nil {
		return nil, nil, err
	}
	r.track(reference.Type, resolved.Lease)
	if resolved.Lease == nil || resolved.Lease.ExpiresAt.IsZero() {
		problem := fmt.Errorf("%s: its temporary credential for %s has no expiry", r.clients[reference.Type].Binary().Path, reference)
		return nil, nil, r.refuse(ctx, reference.Type, resolved.Lease, problem)
	}
	connection, err := model(reference, resolved)
	if err != nil {
		return nil, nil, r.refuse(ctx, reference.Type, resolved.Lease, err)
	}
	return connection, resolved.Lease, nil
}

// refuse is problem with a credential that is not handed out, whose lease it
// releases. One that is not released stays tracked, for Close to try again.
func (r *Registry) refuse(ctx context.Context, typ string, lease *Lease, problem error) error {
	if lease == nil || lease.ID == "" {
		return problem
	}
	return errors.Join(problem, r.Release(ctx, typ, lease.ID))
}

// Inject is what a command needs to use the connection request names.
func (r *Registry) Inject(ctx context.Context, request InjectRequest) (Injection, error) {
	reference, ok := ParseReference(request.Ref)
	if !ok {
		return Injection{}, fmt.Errorf("%q is not a connection://<type>/<name>[/<child>] reference", request.Ref)
	}
	if err := r.requires(ctx, reference.Type, CapabilityInject); err != nil {
		return Injection{}, err
	}
	var injection Injection
	err := r.call(ctx, reference.Type, MethodInject, request, &injection)
	return injection, err
}

// Renew extends a lease on a connection of typ.
func (r *Registry) Renew(ctx context.Context, typ, id string) (Lease, error) {
	var lease Lease
	err := r.call(ctx, typ, MethodRenew, LeaseRequest{ID: id}, &lease)
	return lease, err
}

// Release ends a lease on a connection of typ.
func (r *Registry) Release(ctx context.Context, typ, id string) error {
	if err := r.call(ctx, typ, MethodRelease, LeaseRequest{ID: id}, nil); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.leases, leaseKey{typ, id})
	return nil
}

// Close releases every lease still held and stops the plugins.
func (r *Registry) Close(ctx context.Context) error {
	if r == nil {
		return nil
	}
	r.life.Lock()
	r.closed = true
	r.life.Unlock()
	r.mu.Lock()
	leases := slices.Collect(maps.Keys(r.leases))
	r.mu.Unlock()
	var problems []error
	for _, lease := range leases {
		if err := r.Release(ctx, lease.typ, lease.id); err != nil {
			problems = append(problems, fmt.Errorf("release %s lease: %w", lease.typ, err))
		}
	}
	for _, client := range r.clients {
		problems = append(problems, client.Close())
	}
	return errors.Join(problems...)
}

// Attach makes ctx resolve the plugins' references, passing every other one to
// the resolver ctx already had. A reference both can answer is an error naming
// the stored connection, rather than one hiding the other.
func (r *Registry) Attach(ctx dbcontext.Context) dbcontext.Context {
	if len(r.Types()) == 0 {
		return ctx
	}
	next := ctx.ConnectionResolver()
	return ctx.WithConnectionResolver(func(ctx dbcontext.Context, reference string) (*models.Connection, error) {
		parsed, owned := r.Owns(reference)
		if !owned {
			if next == nil {
				return nil, nil
			}
			return next(ctx, reference)
		}
		var stored *models.Connection
		if next != nil {
			var err error
			if stored, err = next(ctx, reference); err != nil {
				return nil, err
			}
		}
		if err := r.Conflict(ctx.DB(), stored, parsed); err != nil {
			return nil, err
		}
		return r.Resolve(ctx, parsed)
	})
}

// Conflict is an error when reference, one of a plugin's, is also what answered
// is stored as, or a row of db, naming the stored connection. Either may be nil.
func (r *Registry) Conflict(db *gorm.DB, answered *models.Connection, reference Reference) error {
	stored := answered
	if stored == nil || !stores(stored, reference) {
		if stored = nil; db != nil {
			row := models.Connection{Namespace: reference.Type, Name: reference.Name}
			if reference.Child != "" {
				row = models.Connection{Type: reference.Type, Namespace: reference.Name, Name: reference.Child}
			}
			var rows []*models.Connection
			if err := db.Where(&row).Limit(1).Find(&rows).Error; err != nil {
				return fmt.Errorf("look for a stored connection named %s: %w", reference, err)
			}
			if len(rows) > 0 {
				stored = rows[0]
			}
		}
	}
	if stored == nil {
		return nil
	}
	return fmt.Errorf("%s names both a stored connection (%s) and one from %s: rename the stored connection",
		reference, cmp.Or(stored.Source, stored.ID.String()), r.clients[reference.Type].Binary().Path)
}

// stores reports whether stored is itself named reference. A store also
// answers connection://<ns>/<name> with a connection of no namespace, which
// only shares the name.
func stores(stored *models.Connection, reference Reference) bool {
	if reference.Child == "" {
		return stored.Namespace == reference.Type && stored.Name == reference.Name
	}
	return stored.Type == reference.Type && stored.Namespace == reference.Name && stored.Name == reference.Child
}

// Missing explains a reference nothing answers whose first part may be a type
// no plugin was found for; nil when a plugin was.
func (r *Registry) Missing(reference string) error {
	parsed, ok := ParseReference(reference)
	if !ok || slices.Contains(r.Types(), parsed.Type) {
		return nil
	}
	for _, binary := range r.Binaries() {
		if binary.Type == parsed.Type {
			return fmt.Errorf("%s: %s", binary.Path, binary.Problem)
		}
	}
	return fmt.Errorf("connection %s was not found: nothing is stored under that name, and there is no %s%s executable in %s or $PATH", reference, prefix, parsed.Type, DirVariable)
}

func (r *Registry) client(typ string) (*client, error) {
	if r != nil {
		if client, ok := r.clients[typ]; ok {
			return client, nil
		}
	}
	if err := r.Missing(Reference{Type: typ, Name: "*"}.String()); err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("no plugin adds connection type %q", typ)
}

func (r *Registry) call(ctx context.Context, typ, method string, params, result any) error {
	client, err := r.client(typ)
	if err != nil {
		return err
	}
	return client.Call(ctx, method, params, result)
}

func (r *Registry) requires(ctx context.Context, typ string, capability Capability) error {
	info, err := r.Info(ctx, typ)
	if err != nil {
		return err
	}
	if !slices.Contains(info.Capabilities, capability) {
		return Refuse(ReasonUnsupported, "%s connections do not support %q (they support: %s)", typ, capability, capabilities(info))
	}
	return nil
}

func capabilities(info Info) string {
	if len(info.Capabilities) == 0 {
		return "none"
	}
	names := make([]string, 0, len(info.Capabilities))
	for _, capability := range info.Capabilities {
		names = append(names, string(capability))
	}
	return strings.Join(names, ", ")
}

func (r *Registry) track(typ string, lease *Lease) {
	if lease == nil || lease.ID == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.leases[leaseKey{typ, lease.ID}] = struct{}{}
}

// model is resolved as the rest of commons-db uses it. Its namespace and name
// spell reference back, and its id, stable across runs, keeps what is cached
// about one connection apart from another's.
func model(reference Reference, resolved Resolved) (*models.Connection, error) {
	connection, err := crd.ToModel(&crd.Connection{ObjectMeta: metav1.ObjectMeta{Name: reference.path(), Namespace: reference.Type}, Spec: resolved.Connection})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", reference, err)
	}
	identify(&connection, reference)
	connection.UpdatedAt = resolved.UpdatedAt
	if resolved.Lease != nil {
		connection.ExpiresAt = &resolved.Lease.ExpiresAt
	}
	return &connection, nil
}

// Model is entry as a list of connections shows it.
func (e Entry) Model() (*models.Connection, error) {
	reference, ok := ParseReference(e.Ref)
	if !ok {
		return nil, fmt.Errorf("plugin connection %q has the reference %q, not connection://<type>/<name>", e.Name, e.Ref)
	}
	if server, err := url.Parse(e.URL); err != nil || server.User != nil {
		return nil, fmt.Errorf("plugin connection %q has a URL that cannot be read, or holds a credential", e.Name)
	}
	connection := &models.Connection{Name: reference.path(), Namespace: reference.Type, Type: e.Type, URL: e.URL, Properties: maps.Clone(e.Properties), UpdatedAt: e.UpdatedAt}
	identify(connection, reference)
	return connection, nil
}

// ReferenceOf is the reference of a connection a plugin answered; false for
// any other connection.
func ReferenceOf(connection *models.Connection) (Reference, bool) {
	if !strings.HasPrefix(connection.Source, "plugin://") {
		return Reference{}, false
	}
	return ParseReference(scheme + connection.Namespace + "/" + connection.Name)
}

func identify(connection *models.Connection, reference Reference) {
	connection.ID = uuid.NewSHA1(uuid.NameSpaceURL, []byte(reference.String()))
	connection.Source = "plugin://" + prefix + reference.Type
	connection.Virtual, connection.ReadOnly = true, true
}
