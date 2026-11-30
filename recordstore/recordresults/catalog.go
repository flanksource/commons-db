package recordresults

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/profilestore"
	"github.com/flanksource/commons-db/recordstore"
)

var errReadOnly = errors.New("record result profiles are read-only")

var _ profilestore.VirtualStore = (*Registry)(nil)

// List returns every result profile by name, first declaring every kind the
// catalog gained since, for a registry serving its catalog's kinds.
func (r *Registry) List(ctx context.Context) ([]query.Profile, error) {
	if r.catalogKinds {
		if err := r.recordCatalogKinds(ctx); err != nil {
			return nil, err
		}
	}
	r.mu.RLock()
	names := make([]string, 0, len(r.results))
	for name := range r.results {
		names = append(names, name)
	}
	r.mu.RUnlock()
	items := make([]query.Profile, 0, len(names))
	for _, name := range names {
		profile, err := r.current(name)
		if err != nil {
			return nil, err
		}
		items = append(items, profile)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Name < items[j].Name })
	return items, nil
}

// Get returns the result profile named name. A registry serving its catalog's
// kinds looks for one it does not serve yet in the catalog first: another
// process may have recorded it since.
func (r *Registry) Get(ctx context.Context, name string) (query.Profile, error) {
	if r.catalogKinds && !r.IsVirtual(name) {
		if err := r.recordCatalogKinds(ctx); err != nil {
			return query.Profile{}, err
		}
	}
	return r.current(name)
}

// current is the profile named name, rebuilt first for a dynamic type whose
// table gained columns since the profile was built.
func (r *Registry) current(name string) (query.Profile, error) {
	r.mu.RLock()
	result, ok := r.results[name]
	r.mu.RUnlock()
	if !ok {
		return query.Profile{}, fmt.Errorf("record result profile %q not found", name)
	}
	if result.registration == nil {
		return result.profile, nil
	}
	table, err := r.index.Table(result.Kind)
	if err != nil {
		return query.Profile{}, err
	}
	if len(table.Columns) == result.tableColumns {
		return result.profile, nil
	}
	profile, err := r.resultProfile(table, *result.registration)
	if err != nil {
		return query.Profile{}, fmt.Errorf("result type %q: %w", result.Kind, err)
	}
	profile.Presenter = result.registration.presenter
	result.profile, result.tableColumns = profile, len(table.Columns)
	r.mu.Lock()
	r.results[name] = result
	r.mu.Unlock()
	return profile, nil
}

// Peek is Get: reading a result profile has no expiry to slide.
func (r *Registry) Peek(ctx context.Context, name string) (query.Profile, error) {
	return r.Get(ctx, name)
}

// IsVirtual reports whether name is a result profile.
func (r *Registry) IsVirtual(name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.results[name]
	return ok
}

func (r *Registry) Save(context.Context, query.Profile) error { return errReadOnly }

func (r *Registry) Update(context.Context, string, query.Profile, profilestore.UpdateOptions) error {
	return errReadOnly
}

func (r *Registry) Delete(context.Context, string) error { return errReadOnly }

// owns answers only to the index connection's id and to its reference in the
// registry's namespace. A bare name, or the name outside that namespace, may
// be a connection someone else configured, and resolving it here would read
// that connection's queries against the record index.
func (r *Registry) owns(reference string) bool {
	return reference == r.connection.ID.String() || reference == r.connectionReference()
}

// ResolveConnection is the dbcontext.ConnectionResolver for the index
// connection. Any other reference is not the registry's to answer, so it
// reports none and resolution carries on.
func (r *Registry) ResolveConnection(_ dbcontext.Context, reference string) (*models.Connection, error) {
	if !r.owns(reference) {
		return nil, nil
	}
	connection := r.connection
	return &connection, nil
}

// BeforeExecute is the profilestore.BeforeExecuteFunc for result profiles: it
// catches every requested stream up, then holds one lease across the whole
// read batch. Revalidation under that lease closes the gap in which a sweep can
// remove an index stream after Ensure returns but before its query starts.
// A stream that does not exist, or that holds another result type, is
// profilestore.ErrProfileDataNotFound — an empty page would say "nothing matched"
// about a stream nobody wrote. Every other profile passes through untouched.
func (r *Registry) BeforeExecute(ctx context.Context, reads []profilestore.ReadRequest) (func(), error) {
	targets, err := r.readTargets(ctx, reads)
	if err != nil {
		return nil, err
	}
	if len(targets) == 0 {
		return func() {}, nil
	}
	for attempt := 0; attempt < 2; attempt++ {
		if err := r.ensureTargets(ctx, targets); err != nil {
			return nil, err
		}
		release := r.index.Lease()
		err := r.validateTargets(ctx, targets)
		if err == nil {
			if r.onQuery != nil {
				return sync.OnceFunc(func() {
					release()
					r.RecordQuery(ctx)
				}), nil
			}
			return release, nil
		}
		release()
		if !errors.Is(err, recordstore.ErrNotFound) || attempt == 1 {
			return nil, notFound(err)
		}
	}
	panic("unreachable")
}

// RecordQuery observes a validated native read that bypasses BeforeExecute.
func (r *Registry) RecordQuery(ctx context.Context) {
	if r.onQuery != nil {
		r.onQuery(context.WithoutCancel(ctx), r.index.Path())
	}
}

type readTarget struct {
	mirror
	kind string
}

func (r *Registry) readTargets(ctx context.Context, reads []profilestore.ReadRequest) ([]readTarget, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	targets := make([]readTarget, 0, len(reads))
	seen := make(map[string]readTarget, len(reads))
	for _, read := range reads {
		result, ok := r.results[read.Profile.Name]
		if !ok {
			continue
		}
		mirrors, err := r.readMirrors(ctx, read, result)
		if err != nil {
			return nil, err
		}
		for _, name := range result.baseOnly {
			if _, named := read.Params[name]; named {
				return nil, fmt.Errorf("%w: profile %q is a view of %q results and takes no %s param; read %q for it",
					profilestore.ErrProfileRequestInvalid, read.Profile.Name, result.Kind, name, result.Profile)
			}
		}
		for _, target := range mirrors {
			target := readTarget{mirror: target, kind: result.Kind}
			if previous, ok := seen[target.index]; ok {
				if previous.kind != target.kind {
					return nil, fmt.Errorf("%w: stream %q is requested as both %q and %q results",
						profilestore.ErrProfileDataNotFound, target.stream, previous.kind, target.kind)
				}
				continue
			}
			seen[target.index] = target
			targets = append(targets, target)
		}
	}
	return targets, nil
}

// readMirrors are the index streams a read of result reads: the streams its
// streams param lists, or the one its stream param names.
func (r *Registry) readMirrors(ctx context.Context, read profilestore.ReadRequest, result registeredResult) ([]mirror, error) {
	if result.streams {
		entries, err := requestedStreams(read.Profile.Name, read.Params)
		if err != nil {
			return nil, err
		}
		mirrors := make([]mirror, len(entries))
		indexes := make([]string, len(entries))
		for index, entry := range entries {
			if mirrors[index], err = r.listedStream(ctx, entry); err != nil {
				return nil, err
			}
			indexes[index] = mirrors[index].index
		}
		// The query binds the list as it reads the index: one id each.
		read.Params[streamsParam] = indexes
		return mirrors, nil
	}
	stream, err := requestedStream(read.Profile.Name, read.Params)
	if err != nil {
		return nil, err
	}
	if source, bound := read.Params[sourceStreamParam].(string); bound {
		stream = source
	}
	target, err := r.ownStream(ctx, stream)
	if err != nil {
		return nil, err
	}
	if r.router != nil {
		// The query reads the index by the routed id; the request's route is
		// only known here, so it is bound into the params the read runs with.
		read.Params[streamParam], read.Params[sourceStreamParam] = target.index, target.stream
	}
	return []mirror{target}, nil
}

func (r *Registry) ensureTargets(ctx context.Context, targets []readTarget) error {
	for _, target := range targets {
		if err := r.ensure(ctx, target.mirror); err != nil {
			return notFound(err)
		}
	}
	return nil
}

func (r *Registry) validateTargets(ctx context.Context, targets []readTarget) error {
	for _, target := range targets {
		meta, err := r.index.Meta(ctx, target.index)
		if err != nil {
			return err
		}
		if meta.Kind != target.kind {
			return fmt.Errorf("%w: stream %q holds %q results, not %q",
				profilestore.ErrProfileDataNotFound, target.stream, meta.Kind, target.kind)
		}
	}
	return nil
}

// requestedStream is the stream a request names. A missing or malformed id is
// the caller's to fix, so it is profilestore.ErrProfileRequestInvalid.
func requestedStream(profile string, params map[string]any) (string, error) {
	value, ok := params[streamParam]
	stream, isString := value.(string)
	if !ok || !isString || stream == "" {
		return "", fmt.Errorf("%w: profile %q reads one record stream; pass its id as the %s param",
			profilestore.ErrProfileRequestInvalid, profile, streamParam)
	}
	if err := recordstore.ValidateStream(stream); err != nil {
		return "", fmt.Errorf("%w: %w", profilestore.ErrProfileRequestInvalid, err)
	}
	return stream, nil
}

func notFound(err error) error {
	if errors.Is(err, recordstore.ErrNotFound) {
		return fmt.Errorf("%w: %w", profilestore.ErrProfileDataNotFound, err)
	}
	return err
}
