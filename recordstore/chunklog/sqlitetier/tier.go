// Package sqlitetier builds a sqlite copy of chunklog streams, full or
// filtered, as partition dbs uploaded beside the chunks, for SQL aggregation.
//
// A Builder is a chunklog.PassHook: the compactor runs it on every stream it
// compacted, under its lease. It folds the stream's committed rows after the
// tier's watermark into partition dbs keyed by the rows' writer time, then
// commits a new generation of the tier's Manifest.
//
// Fencing: every db is uploaded under a name no other attempt uses, and the
// generation's manifest is created only if absent (Store.PutIfAbsent). Of two
// compactors folding from the same generation, exactly one creates the next;
// the other deletes its uploads and fails with ErrLostRace. The lease is also
// checked just before the manifest is written, so a compactor that knows it
// lost the lease never tries.
//
// Each kind is a table records_<kind> with typed columns from the kind's
// schema (db/sqlitetable) behind the reserved stream, gseq, chunk_ts,
// chunk_node and chunk_seq columns, and a view <kind> reading it under the
// declared column names. recordstore/sqlite.Open is not used: it numbers rows
// with its own per-stream seqs and keys tables on them, versions its catalog
// for a long-lived replicated file and runs a retention sweeper, none of which
// fit a file rebuilt from gseq-ordered rows and replaced on every pass.
package sqlitetier

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/chunklog"
)

// ErrLostRace reports a pass whose generation a rival compactor committed
// first.
var ErrLostRace = errors.New("sqlite tier: another compactor committed this generation first")

// Tier is one sqlite copy of the store.
type Tier struct {
	// Name names the tier's objects; it matches ^[A-Za-z0-9_-]{1,64}$.
	Name string
	// Kinds limits the tier to these kinds; empty takes every kind.
	Kinds []string
	// Where keeps only the rows this CEL expression over `row` selects.
	Where string
	// Fields keeps or drops fields of the rows kept.
	Fields chunklog.FieldFilter
	// Partition is the writer-time window of one db; zero keeps one db.
	Partition time.Duration
	// Retain drops partitions that ended longer ago than this; zero keeps
	// every partition. It needs a Partition.
	Retain time.Duration
	// Schema resolves each kind's columns.
	Schema recordstore.SchemaResolver
}

// Options are what a Builder works with.
type Options struct {
	Store  chunklog.Store
	Prefix string
	// Reader reads the committed rows; it must read Store under Prefix.
	Reader *chunklog.Reader
	// Dir holds the dbs being built.
	Dir string
	// OrphanAge is how old an uploaded db no manifest names must be before it
	// is taken for a failed attempt's leftovers and deleted; zero is ten
	// minutes.
	OrphanAge time.Duration
	Events    chunklog.Publisher
	Now       func() time.Time
}

// Builder folds streams into a tier.
type Builder struct {
	options Options
	tier    Tier
	where   *query.RowExpr

	mu     sync.Mutex
	tables map[string]kindTable
}

// New validates the tier and options.
func New(ctx context.Context, options Options, tier Tier) (*Builder, error) {
	if err := validate(options, tier); err != nil {
		return nil, err
	}
	if options.OrphanAge == 0 {
		options.OrphanAge = 10 * time.Minute
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	b := &Builder{options: options, tier: tier, tables: map[string]kindTable{}}
	if tier.Where != "" {
		where, err := query.CompileRowExpr(dbcontext.NewContext(ctx), tier.Where)
		if err != nil {
			return nil, fmt.Errorf("sqlite tier %s: where: %w", tier.Name, err)
		}
		b.where = where
	}
	return b, nil
}

func validate(options Options, tier Tier) error {
	switch {
	case options.Store == nil || options.Reader == nil:
		return errors.New("sqlite tier: a store and a reader are required")
	case strings.TrimSpace(options.Dir) == "":
		return errors.New("sqlite tier: a build directory is required")
	case tier.Schema == nil:
		return fmt.Errorf("sqlite tier %s: a schema resolver is required", tier.Name)
	case len(tier.Fields.Keep) > 0 && len(tier.Fields.Drop) > 0:
		return fmt.Errorf("sqlite tier %s: sets both Fields.Keep and Fields.Drop", tier.Name)
	case tier.Partition < 0 || tier.Retain < 0 || options.OrphanAge < 0:
		return fmt.Errorf("sqlite tier %s: Partition, Retain and OrphanAge cannot be negative", tier.Name)
	case tier.Retain > 0 && tier.Partition == 0:
		return fmt.Errorf("sqlite tier %s: Retain drops whole partitions, so it needs a Partition", tier.Name)
	}
	if err := chunklog.ValidateNode(tier.Name); err != nil {
		return fmt.Errorf("sqlite tier name: %w", err)
	}
	for _, kind := range tier.Kinds {
		if err := recordstore.ValidateKind(kind); err != nil {
			return fmt.Errorf("sqlite tier %s: %w", tier.Name, err)
		}
	}
	return nil
}

// selects reports whether the tier takes kind.
func (b *Builder) selects(kind string) bool {
	return len(b.tier.Kinds) == 0 || slices.Contains(b.tier.Kinds, kind)
}

// start is the start of the partition a row written at ts falls in.
func (b *Builder) start(ts time.Time) int64 {
	if b.tier.Partition == 0 {
		return 0
	}
	return ts.Truncate(b.tier.Partition).UnixNano()
}

// retainedFrom is the earliest partition start Retain keeps, or false when
// every partition is kept.
func (b *Builder) retainedFrom() (int64, bool) {
	if b.tier.Retain == 0 {
		return 0, false
	}
	return b.options.Now().Add(-b.tier.Retain).Add(-b.tier.Partition).UnixNano(), true
}
