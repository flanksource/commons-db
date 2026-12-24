package context

import (
	gocontext "context"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	commons "github.com/flanksource/commons/context"
	"github.com/flanksource/commons/logger"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/samber/lo"
	"github.com/samber/oops"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
	"gorm.io/gorm"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/flanksource/commons-db/cache"
	dutyGorm "github.com/flanksource/commons-db/gorm"
	dutyKubernetes "github.com/flanksource/commons-db/kubernetes"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/otel"
	"github.com/flanksource/commons-db/types"
)

func init() {
	logger.SkipFrameSuffixes = append(logger.SkipFrameSuffixes, "context/context.go")
}

type Context struct {
	commons.Context
}

// ConnectionResolver answers a connection reference from somewhere other than
// the connections table — an in-memory catalog, or a host application whose
// connections are its own configuration rather than rows.
//
// It takes the context so a resolver can answer per request. The reference
// alone is not always enough to identify a connection: a server that serves
// several environments resolves the same reference to a different database for
// each, and that choice travels on the request, not in the name.
type ConnectionResolver func(ctx Context, reference string) (*models.Connection, error)
type ConnectionLeaseResolver func(string) (func(), error)

type connectionResolverKey struct{}
type connectionLeaseResolverKey struct{}

type connectionResolverState struct {
	resolver ConnectionResolver
	scope    string
}

var connectionResolverScopes atomic.Uint64

func (k Context) WithConnectionResolver(resolver ConnectionResolver) Context {
	if resolver == nil {
		panic("connection resolver is required")
	}
	return k.WithValue(connectionResolverKey{}, connectionResolverState{
		resolver: resolver,
		scope:    strconv.FormatUint(connectionResolverScopes.Add(1), 10),
	})
}

// WithConnectionCacheScope names what the context's connection resolver
// answers from, in place of an identity of its own. A host that builds a
// resolver for every request gives those that resolve every reference alike one
// scope, so that what is cached for one request serves the next.
func (k Context) WithConnectionCacheScope(scope string) Context {
	resolver := k.connectionResolver()
	if resolver == nil || scope == "" {
		panic("a connection cache scope needs a connection resolver and a name")
	}
	return k.WithValue(connectionResolverKey{}, connectionResolverState{resolver: resolver, scope: scope})
}

// ConnectionResolver is the resolver this context asks before the connections
// table, nil when it has none; a resolver attached over it chains to it.
func (k Context) ConnectionResolver() ConnectionResolver { return k.connectionResolver() }

func (k Context) connectionResolver() ConnectionResolver {
	state, _ := k.Value(connectionResolverKey{}).(connectionResolverState)
	return state.resolver
}

// CanResolveConnectionReferences reports whether this context owns connection
// reference resolution. Providers may also accept connection:// references and
// resolve them through a provider-specific seam.
func (k Context) CanResolveConnectionReferences() bool {
	return k.connectionResolver() != nil || k.DB() != nil
}

func (k Context) ConnectionCacheScope() string {
	if state, ok := k.Value(connectionResolverKey{}).(connectionResolverState); ok && state.resolver != nil {
		return fmt.Sprintf("resolver:%s:namespace:%s", state.scope, k.GetNamespace())
	}
	if database := k.DB(); database != nil {
		return fmt.Sprintf("db:%p:namespace:%s", database, k.GetNamespace())
	}
	return "unscoped:namespace:" + k.GetNamespace()
}

func (k Context) WithConnectionLeaseResolver(resolver ConnectionLeaseResolver) Context {
	if resolver == nil {
		panic("connection lease resolver is required")
	}
	return k.WithValue(connectionLeaseResolverKey{}, resolver)
}

func (k Context) AcquireConnectionLease(reference string) (func(), error) {
	resolver, _ := k.Value(connectionLeaseResolverKey{}).(ConnectionLeaseResolver)
	if resolver == nil {
		return func() {}, nil
	}
	release, err := resolver(reference)
	if err != nil {
		return nil, err
	}
	if release == nil {
		return func() {}, nil
	}
	return release, nil
}

func (k Context) Oops(tags ...string) oops.OopsErrorBuilder {
	var args []any

	for k, v := range k.GetLoggingContext() {
		args = append(args, k, v)
	}
	return oops.With(args...).Tags(tags...).WithContext(k.Context)
}

func New(opts ...commons.ContextOptions) Context {
	return NewContext(gocontext.Background(), opts...)
}

func NewContext(baseCtx gocontext.Context, opts ...commons.ContextOptions) Context {
	baseOpts := []commons.ContextOptions{
		commons.WithDebugFn(func(ctx commons.Context) *bool {
			for _, o := range Objects(ctx) {
				annotations := getObjectMeta(o).Annotations
				if annotations != nil && (annotations["debug"] == "true" || annotations["trace"] == "true") {
					return lo.ToPtr(true)
				}
			}
			return nil
		}),
		commons.WithTraceFn(func(ctx commons.Context) *bool {
			for _, o := range Objects(ctx) {
				annotations := getObjectMeta(o).Annotations
				if annotations != nil && annotations["trace"] == "true" {
					return lo.ToPtr(true)
				}
			}
			return nil
		}),
	}
	baseOpts = append(baseOpts, opts...)
	ctx := commons.NewContext(
		baseCtx,
		baseOpts...,
	)
	if ctx.Logger == nil {
		ctx.Logger = logger.StandardLogger()
	}
	return Context{
		Context: ctx,
	}
}

func (k Context) String() string {
	s := []string{}
	if k.IsTrace() {
		s = append(s, "[trace]")
	} else if k.IsDebug() {
		s = append(s, "[debug]")
	}

	s = append(s, fmt.Sprintf("logger={%s}", k.Context.String()))

	if ns := k.GetNamespace(); ns != "" {
		s = append(s, fmt.Sprintf("namespace=%s", ns))
	}
	if name := k.GetName(); name != "" {
		s = append(s, fmt.Sprintf("name=%s", name))
	}
	return strings.Join(s, " ")
}

func (k Context) WithTimeout(timeout time.Duration) (Context, gocontext.CancelFunc) {
	ctx, cancelFunc := k.Context.WithTimeout(timeout)
	return Context{
		Context: ctx,
	}, cancelFunc
}

// WithCancel derives a context this caller can stop, keeping everything the
// parent carries — the database, the logger, the connection resolver and the
// rest of its values.
//
// It is what a fan-out needs and neither WithTimeout nor WithDeadline can give
// it: work stopped by its siblings failing is stopped at no particular instant.
// Only the cancellation is swapped, because reconstructing the commons context
// would drop the debug and trace predicates it holds unexported.
func (k Context) WithCancel() (Context, gocontext.CancelFunc) {
	ctx, cancelFunc := gocontext.WithCancel(k.Context)
	inner := k.Context
	inner.Context = ctx
	return Context{Context: inner}, cancelFunc
}

func (k Context) WithDeadline(deadline time.Time) (Context, gocontext.CancelFunc) {
	ctx, cancelFunc := k.Context.WithDeadline(deadline)
	return Context{
		Context: ctx,
	}, cancelFunc
}

func (k Context) WithValue(key, val any) Context {
	return Context{
		Context: k.Context.WithValue(key, val),
	}
}

// // Deprecated: use WithValue
func (k Context) WithAnyValue(key, val any) Context {
	return k.WithValue(key, val)
}

func (k Context) WithAppendObject(object any) Context {
	return k.WithObject(append(k.Objects(), object)...)
}

// Order the objects from parent -> child
func (k Context) WithObject(object ...any) Context {
	var logNames []string
	ctx := k

	for _, o := range object {
		switch v := o.(type) {
		case models.NamespaceScopeAccessor:
			ctx = ctx.WithNamespace(v.GetNamespace())
		}
		switch v := o.(type) {
		case models.LogNameAccessor:
			logNames = append(logNames, v.LoggerName())
		}
	}
	ctx = ctx.WithValue("object", object)
	if len(logNames) > 0 {
		ctx.Logger = logger.GetLogger(strings.Join(logNames, "."))
	}
	return ctx
}

func (k Context) Verbose() logger.Logger {
	var args []any
	for k, v := range k.GetLoggingContext() {
		if lo.IsNotEmpty(v) {
			args = append(args, k, v)
		}
	}

	return k.Logger.WithValues(args...)
}

func (k Context) Objects() []any {
	return Objects(k.Context)
}

func (k Context) WithTopology(topology any) Context {
	return k.WithValue("topology", topology)
}

// Rbac subject
func (k Context) WithSubject(subject string) Context {
	k.GetSpan().SetAttributes(attribute.String("rbac-subject", subject))
	return k.WithValue("rbac-subject", subject)
}

func (k Context) Subject() string {
	subject := k.Value("rbac-subject")
	if subject != nil {
		return subject.(string)
	}

	return ""
}

func (k Context) WithoutName() Context {
	k.Logger = logger.GetLogger()
	return k
}

func (k Context) WithName(name string) Context {
	k.Logger = k.Logger.Named(name)
	return k
}

func (k Context) WithTrace() Context {
	return Context{
		Context: k.Context.WithTrace(),
	}
}

func (k Context) WithDebug() Context {
	return Context{
		Context: k.Context.WithDebug(),
	}
}

type KubernetesConnection interface {
	Populate(Context, bool) (kubernetes.Interface, *rest.Config, error)
	Hash() string
	CanExpire() bool
	String() string
}

func (k Context) WithKubernetes(conn KubernetesConnection) Context {
	if conn == nil {
		return k
	}
	return k.WithValue("kubernetes-connection", conn)
}

func (k Context) WithNamespace(namespace string) Context {
	return k.WithValue("namespace", namespace)
}

func (k Context) WithDB(db *gorm.DB, pool *pgxpool.Pool) Context {
	return k.WithValue("db", db).WithValue("pgxpool", pool)
}

// WithConnectionString sets the connection string for the database
func (k Context) WithConnectionString(connectionString string) Context {
	return k.WithValue("dbConnectionString", connectionString)
}

// ConnectionString returns the connection string for the database
func (k Context) ConnectionString() string {
	cn := k.Value("dbConnectionString")
	if cn == nil {
		return ""
	}
	return cn.(string)
}

// Returns a new named logger, the default db log level starts at INFO for DDL
// and then increases to TRACE1 depending on the query type and rows returned
// set a baseLevel at Debug, will increase all the levels by 1
func (k Context) WithDBLogger(name string, baseLevel any) Context {
	db := k.DB().Session(&gorm.Session{
		Context: k.Context,
	})
	db.Logger = db.Logger.(*dutyGorm.SqlLogger).WithLogger(name, baseLevel)
	return k.WithValue("db", db)
}

// Changes the minimum log level for db statements
func (k Context) WithDBLogLevel(level any) Context {
	db := k.DB().Session(&gorm.Session{
		Context: k.Context,
	})
	db.Logger = db.Logger.(*dutyGorm.SqlLogger).WithLogLevel(level)
	return k.WithValue("db", db)
}

// FastDB returns a db suitable for high-performance usage, with limited logging and tracing
func (k Context) FastDB(name ...string) *gorm.DB {
	return k.Fast(name...).DB()
}

// Fast with limiting tracing and db logging
func (k Context) Fast(name ...string) Context {
	if len(name) > 0 {
		return k.WithoutTracing().WithDBLogger(name[0], logger.Trace)
	}
	return k.WithoutTracing().WithDBLogger("db", logger.Trace)
}

func (k Context) IsTracing() bool {
	return k.Value(otel.TracePaused) == nil
}

func (k Context) WithoutTracing() Context {
	return k.WithValue(otel.TracePaused, "true")
}

func (k Context) Transaction(fn func(ctx Context, span trace.Span) error, opts ...any) error {
	return k.DB().Transaction(func(tx *gorm.DB) error {
		ctx := k.WithDB(tx, k.Pool())
		for _, opt := range opts {
			switch v := opt.(type) {
			case string:
				ctx, span := ctx.StartSpan(v)
				defer span.End()
				return fn(ctx, span)
			}
		}
		return fn(ctx, noop.Span{})
	})
}

func (k Context) DB() *gorm.DB {
	val := k.Value("db")
	if val == nil {
		return nil
	}

	v, ok := val.(*gorm.DB)
	if !ok || v == nil {
		return nil
	}
	return v.WithContext(k)
}

func (k Context) Pool() *pgxpool.Pool {
	val := k.Value("pgxpool")
	if val == nil {
		return nil
	}
	v, ok := val.(*pgxpool.Pool)
	if !ok || v == nil {
		return nil
	}
	return v

}

// KubeAuthFingerprint generates a unique SHA-256 hash to identify the Kubernetes API server
// and client authentication details from the REST configuration.
func (k Context) KubeAuthFingerprint() string {
	kc, _ := k.Kubernetes()
	if kc == nil {
		return ""
	}
	rc := kc.RestConfig()
	if rc == nil {
		return ""
	}
	return dutyKubernetes.RestConfigFingerprint(rc)
}

func (k Context) KubernetesConnection() KubernetesConnection {
	val := k.Value("kubernetes-connection")
	if val == nil {
		return nil
	}
	if v, ok := val.(KubernetesConnection); ok {
		return v
	}
	return nil
}

var k8sclientcache = cache.NewCache[*KubernetesClient]("k8s-client-cache", 24*time.Hour)

func (k Context) Kubernetes() (*dutyKubernetes.Client, error) {
	conn := k.KubernetesConnection()
	if conn == nil {
		return nil, fmt.Errorf("kubernetes connection not set")
	}
	connHash := conn.Hash()
	cacheKey := fmt.Sprintf("%s|namespace=%s|db=%p", connHash, k.GetNamespace(), k.DB())
	if client, err := k8sclientcache.Get(k, cacheKey); err == nil {
		k.Counter("context_kubernetes_client_cache_hit", "connection", connHash).Add(1)
		if _, err := client.Refresh(k); err != nil {
			return nil, err
		}
		return client.DutyClient(), nil
	}
	client, err := NewKubernetesClient(k, conn, cacheKey)
	if err != nil {
		return nil, err
	}
	_ = k8sclientcache.Set(k, cacheKey, client)
	k.Counter("context_kubernetes_client_cache_miss", "connection", connHash).Add(1)
	return client.DutyClient(), nil
}

type localKubernetesContextKeyType struct{}
type portForwardManagerKey struct{}

var localKubernetesContextKey localKubernetesContextKeyType

var (
	defaultLocalKubernetesOnce sync.Once
	defaultLocalKubernetes     *dutyKubernetes.Client
	defaultLocalKubernetesErr  error
)

func (k Context) WithLocalKubernetes(client *dutyKubernetes.Client) Context {
	return k.WithValue(localKubernetesContextKey, client)
}

// WithPortForwardManager selects a caller-owned manager for workload URL resolution.
func (k Context) WithPortForwardManager(manager *dutyKubernetes.ForwardManager) Context {
	return k.WithValue(portForwardManagerKey{}, manager)
}

func (k Context) LocalKubernetes(kubeconfigPaths ...string) (*dutyKubernetes.Client, error) {
	if client, ok := k.Value(localKubernetesContextKey).(*dutyKubernetes.Client); ok && client != nil {
		return client, nil
	}

	// Explicit paths describe a caller-specific client and must never populate or
	// reuse the process default.
	if len(kubeconfigPaths) > 0 {
		log := logger.GetLogger("k8s")
		client, rc, err := dutyKubernetes.NewClient(log, kubeconfigPaths...)
		if err != nil {
			return nil, err
		}
		return dutyKubernetes.NewKubeClient(log, client, rc), nil
	}

	defaultLocalKubernetesOnce.Do(func() {
		log := logger.GetLogger("k8s")
		client, rc, err := dutyKubernetes.NewClient(log)
		if err != nil {
			defaultLocalKubernetesErr = err
			return
		}
		defaultLocalKubernetes = dutyKubernetes.NewKubeClient(log, client, rc)
	})
	return defaultLocalKubernetes, defaultLocalKubernetesErr
}

func (k Context) Topology() any {
	return k.Value("topology")
}

func (k Context) StartSpan(name string) (Context, trace.Span) {
	ctx, span := k.Context.StartSpan(name)
	for k, v := range k.GetLoggingContext() {
		span.SetAttributes(attribute.String(k, fmt.Sprintf("%v", v)))
	}
	return k.Wrap(ctx).WithName(name), span
}

func (k Context) GetLoggingContext() map[string]any {
	meta := k.GetObjectMeta()
	args := map[string]any{
		"namespace": meta.Namespace,
		"name":      meta.Name,
	}

	for _, o := range k.Objects() {
		switch v := o.(type) {
		case ContextAccessor:
			for k, v := range v.Context() {
				if lo.IsNotEmpty(v) {
					args[k] = v
				}
			}

		case ContextAccessor2:
			for k, v := range v.GetContext() {
				if lo.IsNotEmpty(v) {
					args[k] = v
				}
			}
		}
	}

	if m := k.Value("values"); m != nil {
		for k, v := range m.(map[string]interface{}) {
			if !lo.IsEmpty(v) {
				args[k] = v
			}
		}
	}

	return args
}

func (k Context) WithLoggingValues(args ...interface{}) Context {
	var m map[string]interface{}
	if v := k.Value("values"); v != nil {
		m = v.(map[string]interface{})
	} else {
		m = make(map[string]interface{})
	}

	for i := 0; i < len(args)-1; i = i + 2 {
		m[args[i].(string)] = args[i+1]
	}
	for _, arg := range args {
		k = k.WithValue(reflect.TypeOf(arg).Name(), arg)
	}
	return k.WithValue("values", m)
}

func (k Context) GetObjectMeta() metav1.ObjectMeta {
	var meta metav1.ObjectMeta
	for _, o := range k.Objects() {
		meta = getObjectMeta(o)
		if meta.Name != "" && meta.Namespace != "" {
			return meta
		}
	}
	return meta
}

func (k Context) GetNamespace() string {
	if ns := k.GetObjectMeta().Namespace; ns != "" {
		return ns
	}
	if v, ok := k.Value("namespace").(string); ok && v != "" {
		return v
	}
	return ""
}

func (k Context) GetName() string {
	return k.GetObjectMeta().Name
}

func (k Context) GetLabels() map[string]string {
	return k.GetObjectMeta().Labels
}

func (k Context) GetAnnotations() map[string]string {
	return k.GetObjectMeta().Annotations
}

func (k Context) GetEnvValueFromCache(input types.EnvVar, namespace string) (string, error) {
	return GetEnvValueFromCache(k, input, namespace)
}

func (k Context) GetEnvStringFromCache(env string, namespace string) (string, error) {
	return GetEnvStringFromCache(k, env, namespace)
}

func (k Context) GetSecretFromCache(namespace, name, key string) (string, error) {
	return GetSecretFromCache(k, namespace, name, key)
}

func (k Context) GetConfigMapFromCache(namespace, name, key string) (string, error) {
	return GetConfigMapFromCache(k, namespace, name, key)
}

func (k Context) HydrateConnectionByURL(connectionString string) (*models.Connection, error) {
	return HydrateConnectionByURL(k, connectionString)
}

func (k Context) HydrateConnection(connection *models.Connection, options ...HydrationOptions) (*models.Connection, error) {
	if len(options) > 1 {
		return nil, fmt.Errorf("connection hydration accepts one options value")
	}
	if len(options) == 1 {
		if options[0].Context == nil {
			return nil, fmt.Errorf("connection hydration context is nil")
		}
		k = k.Wrap(options[0].Context)
	}
	if err := k.Err(); err != nil {
		return nil, err
	}
	return HydrateConnection(k, connection)
}

func (k Context) Wrap(ctx gocontext.Context) Context {
	wrapped := NewContext(ctx, commons.WithTracer(k.GetTracer()), commons.WithLogger(k.Logger)).
		WithDB(k.DB(), k.Pool()).
		WithConnectionString(k.ConnectionString()).
		WithKubernetes(k.KubernetesConnection()).
		WithNamespace(k.GetNamespace())
	if client, ok := k.Value(localKubernetesContextKey).(*dutyKubernetes.Client); ok && client != nil {
		wrapped = wrapped.WithLocalKubernetes(client)
	}
	if manager, ok := k.Value(portForwardManagerKey{}).(*dutyKubernetes.ForwardManager); ok && manager != nil {
		wrapped = wrapped.WithPortForwardManager(manager)
	}
	if clients, ok := k.Value(kubeContextClientsKey{}).(KubeContextClients); ok && clients != nil {
		wrapped = wrapped.WithKubeContextClients(clients)
	}
	if state, ok := k.Value(connectionResolverKey{}).(connectionResolverState); ok && state.resolver != nil {
		wrapped = wrapped.WithValue(connectionResolverKey{}, state)
	}
	if resolver, ok := k.Value(connectionLeaseResolverKey{}).(ConnectionLeaseResolver); ok && resolver != nil {
		wrapped = wrapped.WithConnectionLeaseResolver(resolver)
	}
	if defaults, ok := k.Value(connectionDefaultsKey{}).(ConnectionDefaults); ok && defaults != nil {
		wrapped = wrapped.WithConnectionDefaults(defaults)
	}
	if values, ok := k.Value(templateValuesKey{}).(TemplateValues); ok && values != nil {
		wrapped = wrapped.WithTemplateValues(values)
	}
	if scope := secretScopeOf(k); scope != nil {
		wrapped = wrapped.WithValue(secretScopeKey{}, scope)
	}
	return wrapped
}

func stringSliceToMap(s []string) map[string]string {
	m := make(map[string]string)
	for i := 0; i < len(s)-1; i += 2 {
		m[s[i]] = s[i+1]
	}
	return m
}
