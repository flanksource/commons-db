package context

import (
	"cmp"
	gocontext "context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/patrickmn/go-cache"
	"golang.org/x/sync/singleflight"
)

type secretScopeKey struct{}

// secretScope holds, in memory, the values resolved through the contexts that
// carry it.
type secretScope struct {
	ttl    time.Duration
	values *cache.Cache
}

// The lock makes flight registration, cache writes and invalidation atomic.
// Only current in-flight resolutions are tracked.
var (
	envCacheMu sync.Mutex
	envPending = make(map[string]*envResolution)
)

type envResolution struct {
	flight singleflight.Group
	scopes map[*secretScope]struct{}

	// connection is the reference of the connection whose credential this is, ""
	// for any other value. Resolving that can take other lookups, whose parent
	// is then this one.
	connection string
	parent     *envResolution
	// waitsFor is the lookup that this one needs now, parts are all that it
	// needed so far, and expires is when the first of their values does.
	waitsFor *envResolution
	parts    []string
	expires  time.Time
}

type envResolutionKey struct{}

// maxConnectionDepth is how many connections can take their credential from one
// another.
const maxConnectionDepth = 8

func envResolutionOf(ctx gocontext.Context) *envResolution {
	resolution, _ := ctx.Value(envResolutionKey{}).(*envResolution)
	return resolution
}

// needs records that r cannot go on without next. A connection that needs its own
// credential is an error, also when two callers began at two places of the
// cycle, where each would wait for the other. It is called with envCacheMu held,
// as used is.
func (r *envResolution) needs(id string, next *envResolution) error {
	if r == nil {
		return nil
	}
	var cycle []string
	for at := next; at != nil; at = at.waitsFor {
		if at.connection != "" {
			cycle = append(cycle, at.connection)
		}
		if at == r && len(cycle) == 0 {
			return errors.New("a value cannot be resolved with itself")
		}
		if at == r {
			return fmt.Errorf("a connection needs its own credential: %s", strings.Join(append(cycle, cycle[0]), " -> "))
		}
	}
	chain := []string{}
	if next.connection != "" {
		chain = append(chain, next.connection)
	}
	for at := r; at != nil; at = at.parent {
		if at.connection != "" {
			chain = append(chain, at.connection)
		}
	}
	if len(chain) > maxConnectionDepth {
		slices.Reverse(chain)
		return fmt.Errorf("more than %d connections take their credential from one another: %s", maxConnectionDepth, strings.Join(chain, " -> "))
	}
	r.waitsFor, r.parts = next, append(r.parts, id)
	return nil
}

// used records what r was made from, which it cannot outlive.
func (r *envResolution) used(id string, value envValue) {
	if r == nil {
		return
	}
	if !slices.Contains(r.parts, id) {
		r.parts = append(r.parts, id)
	}
	if !value.expires.IsZero() && (r.expires.IsZero() || value.expires.Before(r.expires)) {
		r.expires = value.expires
	}
}

// WithSecretTTL keeps every value resolved through this context and those
// derived from it (secrets, configmaps, helm values, service account tokens,
// 1Password references, credentials of other connections) for ttl, in place of the envvar.*.cache.timeout
// properties; 0 keeps them for as long as the context is in use. A value that
// expires by itself is never kept past its expiry, and failures are not kept.
// The values are this context's own: another call starts afresh, except on a
// context already at ttl, which is returned unchanged.
func (k Context) WithSecretTTL(ttl time.Duration) Context {
	if ttl < 0 {
		panic(fmt.Sprintf("secret TTL is negative: %s", ttl))
	}
	if scope := secretScopeOf(k); scope != nil && scope.ttl == ttl {
		return k
	}
	return k.WithValue(secretScopeKey{}, &secretScope{ttl: ttl, values: cache.New(cache.NoExpiration, 0)})
}

func secretScopeOf(ctx gocontext.Context) *secretScope {
	scope, _ := ctx.Value(secretScopeKey{}).(*secretScope)
	return scope
}

// envValue is a resolved value; expires is zero for one that does not expire
// by itself.
type envValue struct {
	value    string
	resolved time.Time
	expires  time.Time
	// parts are the ids of the values it was made from.
	parts []string
}

// envLookup resolves one value, cached under id. ttl is how long the process
// cache keeps a value that does not expire by itself, and timeout bounds
// resolve: 0 is the timeout of any lookup. connection is the reference of the
// connection whose credential it is, if any.
type envLookup struct {
	id         string
	connection string
	ttl        time.Duration
	timeout    time.Duration
	resolve    func(Context) (value string, expires time.Time, err error)
}

// get is the value the context's secret scope holds, else the process cache's,
// else the resolved one.
func (l envLookup) get(ctx Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	scope, parent := secretScopeOf(ctx), envResolutionOf(ctx)

	envCacheMu.Lock()
	if value, found := l.cachedValue(scope); found {
		parent.used(l.id, value)
		envCacheMu.Unlock()
		return value.value, nil
	}
	pending := envPending[l.id]
	if pending == nil {
		pending = &envResolution{scopes: make(map[*secretScope]struct{}), connection: l.connection, parent: parent}
	}
	if err := parent.needs(l.id, pending); err != nil {
		envCacheMu.Unlock()
		return "", err
	}
	envPending[l.id] = pending
	if scope != nil {
		pending.scopes[scope] = struct{}{}
	}
	resolved := pending.flight.DoChan(l.id, func() (any, error) {
		return l.resolveValue(ctx, pending)
	})
	envCacheMu.Unlock()
	if parent != nil {
		defer func() {
			envCacheMu.Lock()
			defer envCacheMu.Unlock()
			parent.waitsFor = nil
		}()
	}

	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case result := <-resolved:
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if result.Err != nil {
			return "", result.Err
		}
		value := result.Val.(envValue)
		if !value.usable(time.Now(), 0) {
			return "", fmt.Errorf("resolved value expired while waiting for lookup")
		}
		envCacheMu.Lock()
		defer envCacheMu.Unlock()
		parent.used(l.id, value)
		return value.value, nil
	}
}

// cachedValue is called with envCacheMu held.
func (l envLookup) cachedValue(scope *secretScope) (envValue, bool) {
	var maxAge time.Duration
	if scope != nil {
		maxAge = scope.ttl
		if cached, found := scope.values.Get(l.id); found {
			if value := cached.(envValue); value.usable(time.Now(), maxAge) {
				return value, true
			}
		}
	}
	if cached, found := envCache.Get(l.id); found {
		if value := cached.(envValue); value.usable(time.Now(), maxAge) {
			if scope != nil {
				scope.values.Set(l.id, value, cache.NoExpiration)
			}
			return value, true
		}
	}
	return envValue{}, false
}

func (l envLookup) resolveValue(ctx Context, pending *envResolution) (envValue, error) {
	// The shared resolver has its own timeout, independent of its waiters.
	ctx.Context.Context = gocontext.WithoutCancel(ctx.Context.Context)
	resolver, cancel := ctx.WithTimeout(cmp.Or(l.timeout, envLookupTimeout(ctx, false)))
	defer cancel()
	value, expires, err := l.resolve(resolver.WithValue(envResolutionKey{}, pending))

	envCacheMu.Lock()
	defer envCacheMu.Unlock()
	current := envPending[l.id] == pending
	if current {
		delete(envPending, l.id)
	}
	if err != nil {
		return envValue{}, err
	}

	result := envValue{value: value, resolved: time.Now(), expires: expires, parts: pending.parts}
	ttl := l.ttl
	if !expires.IsZero() {
		ttl = expires.Sub(result.resolved)
	}
	if first := pending.expires; !first.IsZero() && (expires.IsZero() || first.Before(expires)) {
		result.expires, ttl = first, min(ttl, first.Sub(result.resolved))
	}
	if !result.expires.IsZero() && ttl <= 0 {
		return envValue{}, fmt.Errorf("resolved value expired before caching")
	}
	if current {
		envCache.Set(l.id, result, ttl)
		for scope := range pending.scopes {
			scope.values.Set(l.id, result, cache.NoExpiration)
		}
	}
	return result, nil
}

func (v envValue) usable(now time.Time, maxAge time.Duration) bool {
	return (v.expires.IsZero() || v.expires.After(now)) &&
		(maxAge == 0 || now.Sub(v.resolved) < maxAge)
}

// dropEnvValue makes the next lookup of id resolve it again, and what it was
// made from.
func dropEnvValue(ctx Context, id string) {
	envCacheMu.Lock()
	defer envCacheMu.Unlock()
	scope, dropped := secretScopeOf(ctx), map[string]struct{}{}
	for ids := []string{id}; len(ids) > 0; {
		id, ids = ids[0], ids[1:]
		if _, done := dropped[id]; done {
			continue
		}
		dropped[id] = struct{}{}
		if pending := envPending[id]; pending != nil {
			ids = append(ids, pending.parts...)
			delete(envPending, id)
		}
		if cached, found := envCache.Get(id); found {
			ids = append(ids, cached.(envValue).parts...)
			envCache.Delete(id)
		}
		if scope == nil {
			continue
		}
		if cached, found := scope.values.Get(id); found {
			ids = append(ids, cached.(envValue).parts...)
			scope.values.Delete(id)
		}
	}
}
