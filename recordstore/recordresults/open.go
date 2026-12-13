package recordresults

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/ndjson"
	"github.com/flanksource/commons-db/recordstore/owner"
	"github.com/flanksource/commons-db/recordstore/sqlite"
)

const (
	// recordsFile is a local durable sqlite store, which is also its own index;
	// indexFile a sqlite index derived from another backend, which may be
	// dropped and rebuilt from it.
	recordsFile = "records.sqlite"
	indexFile   = "index.sqlite"
	ndjsonDir   = "ndjson"

	// privateDir holds the derived indexes of processes that found the shared
	// one held by another, one directory each.
	privateDir = "private"

	// sweepInterval is how often a sqlite file removes expired streams.
	sweepInterval = 10 * time.Minute
)

// OpenOptions configure Open.
type OpenOptions struct {
	// Prefix and ConnectionName name the result profiles and the index
	// connection, as RegistryOptions does.
	Prefix         string
	ConnectionName string

	// Settings say where the files live and how long a stream is kept. With no
	// Source, Settings.Backend is the local store to open, sqlite or ndjson —
	// resolve it first (Settings.Resolve).
	Settings recordstore.Settings

	// Source is a backend the caller routes itself, typically a
	// recordstore.Router over a kv store per tenant, or nil to open
	// Settings.Backend locally. A Source is always mirrored into a derived
	// index of its own, never into a file a route could also write, so one
	// route's streams cannot be read through another. Open owns Source: Close,
	// or a failed Open, closes it.
	Source recordstore.Backend

	// Schemas is the kind catalog the index and Register share. Pass one when
	// Source opens stores of its own that need it — a route's local sqlite
	// file resolves kinds the registry declares; nil makes a fresh one.
	Schemas *recordstore.Schemas

	// Register declares the result types the registry serves.
	Register func(*Registry) error

	// RecordedKinds also serves every kind a RecordSink recorded into the
	// store, read from the sqlite file's catalog as Open finds it and again as
	// List or Get look for a kind it does not serve yet, so a reopened store,
	// or one another process records into, serves them all. It needs a local
	// sqlite store, and refuses a catalog kind a result type declared that
	// Register does not.
	RecordedKinds bool

	// Build names this build in the state published beside a store this
	// process holds, so another process refused it can say who holds it.
	Build string

	TrackIngestion bool
	OnQuery        func(context.Context, string)
}

// Results is an open result store: the backend captures append to, and the
// registry that serves what they appended through the profile engine.
type Results struct {
	// Backend is what a capture appends its rows to. Appending through it wakes
	// every session following the stream.
	Backend *recordstore.Notifier

	// Registry serves the result types over the index.
	Registry *Registry
	index    *sqlite.Backend
	same     bool
	role     func() owner.Role

	closers []io.Closer
}

// Open opens the store options describe:
//
//	Source   Settings.Backend  backend        index
//	nil      sqlite            records.sqlite the same file
//	nil      ndjson            ndjson/        index.sqlite, derived
//	a Router (any)             the Router     index.sqlite, derived
//
// Other processes may open the same directory. The sqlite store is shared
// through an elected owner (see recordstore/owner); ndjson files are held by
// one process, and another is refused with owner.ErrLocked naming it; a
// derived index is held by one process, and another indexes the source into a
// private index of its own, removed once its holder is gone.
func Open(options OpenOptions) (*Results, error) {
	results := &Results{}
	if options.Source != nil {
		results.closers = append(results.closers, options.Source)
	}
	if err := results.open(options); err != nil {
		return nil, errors.Join(err, results.Close())
	}
	return results, nil
}

func (o OpenOptions) validate() error {
	settings := o.Settings
	switch {
	case strings.TrimSpace(settings.Dir) == "":
		return errors.New("result store: a directory is required")
	case settings.TTL <= 0:
		return fmt.Errorf("result store: a positive stream ttl is required, got %s", settings.TTL)
	case o.Register == nil:
		return errors.New("result store: Register must declare the result types it serves")
	case o.RecordedKinds && (o.Source != nil || settings.Backend != recordstore.BackendSQLite):
		return errors.New("result store: RecordedKinds reads a local sqlite store's catalog; open one with no Source")
	case o.Source != nil:
		return nil
	case settings.Backend == recordstore.BackendKV:
		return errors.New("result store: a kv backend is routed per caller; pass it as Source, a recordstore.Router")
	case settings.Backend == "":
		return errors.New("result store: no backend; Resolve the settings to sqlite or ndjson, or pass a Source")
	case settings.Backend != recordstore.BackendSQLite && settings.Backend != recordstore.BackendNDJSON:
		return fmt.Errorf("result store: backend %q is not one Open can open", settings.Backend)
	}
	return nil
}

func (r *Results) open(options OpenOptions) error {
	if err := options.validate(); err != nil {
		return err
	}
	// SQLite creates a file but not the directory it goes in.
	if err := os.MkdirAll(options.Settings.Dir, 0o755); err != nil {
		return fmt.Errorf("result store: create %s: %w", options.Settings.Dir, err)
	}
	schemas := options.Schemas
	if schemas == nil {
		schemas = recordstore.NewSchemas()
	}
	source, index, err := r.openFiles(options, schemas)
	if err != nil {
		return err
	}
	notifier, err := recordstore.NewNotifier(source, recordstore.NotifierOptions{RecheckInterval: FollowRecheckInterval})
	if err != nil {
		return fmt.Errorf("result store: %w", err)
	}
	r.closers = append(r.closers, closerFunc(notifier.StopWatching))
	registry, err := NewRegistry(RegistryOptions{
		Prefix: options.Prefix, Schemas: schemas, Index: index, Source: notifier, ConnectionName: options.ConnectionName,
		OnQuery: options.OnQuery,
	})
	if err != nil {
		return err
	}
	r.closers = append(r.closers, registry)
	if err := options.Register(registry); err != nil {
		return fmt.Errorf("result store: register result types: %w", err)
	}
	if options.RecordedKinds {
		registry.catalogKinds = true
		if err := registry.recordCatalogKinds(context.Background()); err != nil {
			return fmt.Errorf("result store: serve recorded kinds: %w", err)
		}
	}
	r.Backend, r.Registry = notifier, registry
	r.index, r.same = index, recordstore.Backend(source) == recordstore.Backend(index)
	return nil
}

// DeleteStream removes a stream of the expected kind from its source and index.
func (r *Results) DeleteStream(ctx context.Context, stream, kind string) error {
	if err := recordstore.ValidateKind(kind); err != nil {
		return err
	}
	meta, err := r.Backend.Meta(ctx, stream)
	if err != nil && !errors.Is(err, recordstore.ErrNotFound) {
		return err
	}
	if err == nil && meta.Kind != kind {
		return fmt.Errorf("stream %q holds kind %q, not %q", stream, meta.Kind, kind)
	}
	target, targetErr := r.Registry.ownStream(ctx, stream)
	if targetErr != nil {
		return targetErr
	}
	if !r.same {
		indexed, indexErr := r.index.Meta(ctx, target.index)
		if indexErr != nil && !errors.Is(indexErr, recordstore.ErrNotFound) {
			return fmt.Errorf("read stream %q from index: %w", stream, indexErr)
		}
		if indexErr == nil && indexed.Kind != kind {
			return fmt.Errorf("indexed stream %q holds kind %q, not %q", stream, indexed.Kind, kind)
		}
		if indexErr == nil {
			if err := r.index.Delete(ctx, target.index); err != nil {
				return fmt.Errorf("delete stream %q from index: %w", stream, err)
			}
		}
	}
	if errors.Is(err, recordstore.ErrNotFound) {
		return nil
	}
	if err := r.Backend.Delete(ctx, stream); err != nil {
		return fmt.Errorf("delete stream %q from source: %w", stream, err)
	}
	return nil
}

// Role is what this process does with the store: its owner, or a reader
// handing its writes to the owner. A process holding its ndjson files or its
// derived index is their owner; one indexing a source privately is a reader.
func (r *Results) Role() owner.Role { return r.role() }

// RecordsPath returns the configured SQLite path for a local results store.
func RecordsPath(dir string) string { return filepath.Join(dir, recordsFile) }

// openFiles opens the source and the index the options call for.
func (r *Results) openFiles(options OpenOptions, schemas *recordstore.Schemas) (recordstore.Backend, *sqlite.Backend, error) {
	settings := options.Settings
	r.role = func() owner.Role { return owner.RoleOwner }
	if options.Source == nil && settings.Backend == recordstore.BackendSQLite {
		shared, err := OpenSharedSQLite(context.Background(), sqlite.Options{
			Path: RecordsPath(settings.Dir), Schema: schemas.Kind, TTL: settings.TTL, SweepInterval: sweepInterval,
			TrackIngestion: options.TrackIngestion,
		}, options.Build)
		if err != nil {
			return nil, nil, fmt.Errorf("result store: %w", err)
		}
		r.closers = append(r.closers, shared)
		r.role = shared.Role
		return shared.Backend, shared.Backend, nil
	}
	source := options.Source
	if source == nil {
		dir := filepath.Join(settings.Dir, ndjsonDir)
		release, err := owner.Exclusive(dir, options.Build)
		if err != nil {
			return nil, nil, fmt.Errorf("result store: hold ndjson streams: %w", err)
		}
		r.closers = append(r.closers, closerFunc(release))
		local, err := ndjson.New(ndjson.Options{
			Dir: dir, Schema: schemas.Kind, MaxBytes: settings.NDJSONMaxBytes,
			KeepStreams: settings.NDJSONKeepStreams, TTL: settings.TTL, Sealed: settings.NDJSONSealedFormat,
		})
		if err != nil {
			return nil, nil, fmt.Errorf("result store: open ndjson streams: %w", err)
		}
		r.closers = append(r.closers, local)
		source = local
	}
	path, err := r.holdIndex(settings.Dir, options.Build)
	if err != nil {
		return nil, nil, err
	}
	index, err := sqlite.Open(sqlite.Options{Path: path, Schema: schemas.Kind, Derived: true, SweepInterval: sweepInterval})
	if err != nil {
		return nil, nil, fmt.Errorf("result store: open %s: %w", path, err)
	}
	r.closers = append(r.closers, index)
	return source, index, nil
}

// holdIndex holds the derived index under dir and returns its path: the
// shared index.sqlite, or, while another process holds that, a private one of
// this process's under dir/private/, after removing the private indexes whose
// holders are gone. A derived index keeps no expiry of its own: the Indexer
// gives each stream its source's.
func (r *Results) holdIndex(dir, build string) (string, error) {
	path := filepath.Join(dir, indexFile)
	release, err := owner.Exclusive(path, build)
	if err == nil {
		r.closers = append(r.closers, closerFunc(release))
		return path, nil
	}
	if !errors.Is(err, owner.ErrLocked) {
		return "", fmt.Errorf("result store: hold %s: %w", path, err)
	}
	private := filepath.Join(dir, privateDir)
	if err := collectPrivate(private, build); err != nil {
		return "", err
	}
	path = filepath.Join(private, uuid.NewString(), indexFile)
	if release, err = owner.Exclusive(path, build); err != nil {
		return "", fmt.Errorf("result store: hold %s: %w", path, err)
	}
	r.closers = append(r.closers, closerFunc(release))
	r.role = func() owner.Role { return owner.RoleReader }
	return path, nil
}

// collectPrivate removes the private indexes under dir that no process holds.
func collectPrivate(dir, build string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("result store: list private indexes: %w", err)
	}
	for _, entry := range entries {
		held := filepath.Join(dir, entry.Name())
		release, err := owner.Exclusive(filepath.Join(held, indexFile), build)
		if errors.Is(err, owner.ErrLocked) {
			continue
		}
		if err != nil {
			return fmt.Errorf("result store: inspect private index %s: %w", held, err)
		}
		if err := errors.Join(release(), os.RemoveAll(held)); err != nil {
			return fmt.Errorf("result store: remove private index %s: %w", held, err)
		}
	}
	return nil
}

// closerFunc is a release function as an io.Closer.
type closerFunc func() error

func (f closerFunc) Close() error { return f() }

// Close closes everything Open opened, and the Source it was given, in
// reverse order.
func (r *Results) Close() error {
	var errs []error
	for index := len(r.closers) - 1; index >= 0; index-- {
		errs = append(errs, r.closers[index].Close())
	}
	r.closers = nil
	return errors.Join(errs...)
}
