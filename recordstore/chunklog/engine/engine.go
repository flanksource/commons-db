// Package engine queries chunklog streams with SQL over a sqlite tier's
// partition dbs and, optionally, a realtime reader's live db.
//
// A query opens an in-memory sqlite, ATTACHes the partitions of the tier's
// latest generation covering its range and the live db, and creates for each
// kind a TEMP VIEW named after it: the union of the kind's partition rows and
// the live rows no partition holds, both limited to the range by writer time.
// Every view has the tier's reserved columns (stream, gseq, chunk_ts,
// chunk_node, chunk_seq) and the kind's declared columns.
package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/chunklog"
	"github.com/flanksource/commons-db/recordstore/chunklog/live"
	"github.com/flanksource/commons-db/recordstore/chunklog/sqlitetier"
)

// Options configure an Engine.
type Options struct {
	Store  chunklog.Store
	Prefix string
	// Tier names the sqlite tier queried.
	Tier string
	// Schema resolves each kind's columns; it must be the tier's.
	Schema recordstore.SchemaResolver
	// CacheDir keeps downloaded partitions, up to CacheBytes.
	CacheDir   string
	CacheBytes int64
	// Live, when set, adds the rows its db holds that no partition does.
	Live *live.Store
}

// Range bounds a query by writer time: From inclusive, To exclusive; a zero
// bound is open.
type Range struct {
	From, To time.Time
}

// Engine runs SQL over a sqlite tier.
type Engine struct {
	options Options
	cache   *diskCache
}

// New validates options and opens the cache.
func New(options Options) (*Engine, error) {
	switch {
	case options.Store == nil || options.Schema == nil:
		return nil, errors.New("chunklog engine: a store and a schema resolver are required")
	case options.Tier == "":
		return nil, errors.New("chunklog engine: a sqlite tier name is required")
	case strings.TrimSpace(options.CacheDir) == "" || options.CacheBytes <= 0:
		return nil, errors.New("chunklog engine: a cache directory and positive cache bytes are required")
	}
	cache, err := openCache(options.CacheDir, options.CacheBytes, options.Store)
	if err != nil {
		return nil, err
	}
	return &Engine{options: options, cache: cache}, nil
}

// Run evicts the partitions SQLiteUpdated events announce removed, until ctx
// ends.
func (e *Engine) Run(ctx context.Context, events chunklog.Subscriber) error {
	failed := make(chan error, 1)
	err := events.Subscribe(ctx, func(event chunklog.Event) {
		if event.Type != chunklog.SQLiteUpdated {
			return
		}
		if err := e.cache.evict(event.Removed...); err != nil {
			select {
			case failed <- err:
			default:
			}
		}
	}, func() {})
	select {
	case evictErr := <-failed:
		return errors.Join(err, evictErr)
	default:
		return err
	}
}

// queryAttempts bounds how often a query re-reads the tier when a partition
// it was about to fetch was replaced meanwhile.
const queryAttempts = 4

// SQL runs statement over the kinds' views for r. The rows hold the query's
// connection until closed.
func (e *Engine) SQL(ctx context.Context, r Range, statement string) (*sql.Rows, error) {
	if !r.From.IsZero() && !r.To.IsZero() && !r.From.Before(r.To) {
		return nil, fmt.Errorf("chunklog engine: range from %s is not before to %s", r.From, r.To)
	}
	for attempt := 0; attempt < queryAttempts; attempt++ {
		s, err := e.open(ctx, r)
		if errors.Is(err, chunklog.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		rows, err := s.conn.QueryContext(ctx, statement)
		if err != nil {
			return nil, errors.Join(err, s.close())
		}
		go func() { _ = s.close() }()
		return rows, nil
	}
	return nil, fmt.Errorf("chunklog engine: sqlite tier %s kept changing while read %d times", e.options.Tier, queryAttempts)
}

// open attaches what r needs and creates the views.
func (e *Engine) open(ctx context.Context, r Range) (*session, error) {
	manifest, err := sqlitetier.Latest(ctx, e.options.Store, e.options.Prefix, e.options.Tier)
	if err != nil {
		return nil, err
	}
	partitions := manifest.Covering(r.From, r.To)
	if err := checkAttachLimit(len(partitions), e.options.Live != nil); err != nil {
		return nil, err
	}
	s, err := newSession(ctx)
	if err != nil {
		return nil, err
	}
	if err := e.prepare(ctx, s, partitions, r); err != nil {
		return nil, errors.Join(err, s.close())
	}
	return s, nil
}

func (e *Engine) prepare(ctx context.Context, s *session, partitions []sqlitetier.Partition, r Range) error {
	sources := make([]partitionSource, len(partitions))
	for index, partition := range partitions {
		path, err := e.cache.fetch(ctx, partition.Key)
		if err != nil {
			return err
		}
		sources[index].alias = fmt.Sprintf("p%d", index)
		if err := s.attach(ctx, path, sources[index].alias); err != nil {
			return err
		}
		if sources[index].kinds, err = s.strings(ctx, fmt.Sprintf(`SELECT name FROM %s.sqlite_master WHERE type = 'view'`, sources[index].alias)); err != nil {
			return err
		}
	}
	var liveKinds []string
	if e.options.Live != nil {
		if err := s.attach(ctx, e.options.Live.Path(), liveAlias); err != nil {
			return err
		}
		var err error
		if liveKinds, err = s.strings(ctx, fmt.Sprintf(`SELECT DISTINCT kind FROM %s.%s`, liveAlias, live.Table)); err != nil {
			return err
		}
	}
	kinds, err := views(sources, liveKinds, e.columns, r)
	if err != nil {
		return err
	}
	for _, view := range kinds {
		if _, err := s.conn.ExecContext(ctx, view.statement()); err != nil {
			return fmt.Errorf("chunklog engine: view of kind %q: %w", view.kind, err)
		}
	}
	return nil
}

func (e *Engine) columns(kind string) ([]string, error) {
	schema, err := recordstore.ResolveKind(e.options.Schema, kind)
	if err != nil {
		return nil, fmt.Errorf("chunklog engine: %w", err)
	}
	names := make([]string, len(schema.Columns))
	for index, column := range schema.Columns {
		names[index] = column.Name
	}
	return names, nil
}
