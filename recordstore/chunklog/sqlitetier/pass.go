package sqlitetier

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/flanksource/commons-db/lease"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/chunklog"
)

// Pass folds the rows of ref committed after the tier's watermark into its
// partitions and commits the next generation. It is a chunklog.PassHook.
func (b *Builder) Pass(ctx context.Context, held lease.Lease, ref chunklog.StreamRef) error {
	if !b.selects(ref.Kind) {
		return nil
	}
	table, err := b.table(ref.Kind)
	if err != nil {
		return err
	}
	current, err := Latest(ctx, b.options.Store, b.options.Prefix, b.tier.Name)
	if err != nil {
		return err
	}
	if current.Gen > 0 && current.Partition != b.tier.Partition {
		return fmt.Errorf("sqlite tier %s was built with partitions of %s, now %s", b.tier.Name, current.Partition, b.tier.Partition)
	}
	if err := b.collect(ctx, current); err != nil {
		return err
	}
	for {
		f, err := b.fold(ctx, ref, current.Watermarks[ref.String()])
		if err != nil {
			return fmt.Errorf("sqlite tier %s: fold %s: %w", b.tier.Name, ref, err)
		}
		next, removed := b.next(current, ref, f.watermark, nil)
		if f.watermark == current.Watermarks[ref.String()] && len(removed) == 0 {
			return nil
		}
		written, err := b.write(ctx, next.Gen, current, table, ref.Kind, f.rows)
		if err != nil {
			return errors.Join(err, b.discard(ctx, written))
		}
		next, removed = b.next(current, ref, f.watermark, written)
		if err := b.commit(ctx, held, ref, current, next, written, removed); err != nil {
			return err
		}
		if !f.full {
			return nil
		}
		current = next
	}
}

func (b *Builder) table(kind string) (kindTable, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if table, ok := b.tables[kind]; ok {
		return table, nil
	}
	schema, err := recordstore.ResolveKind(b.tier.Schema, kind)
	if err != nil {
		return kindTable{}, fmt.Errorf("sqlite tier %s: %w", b.tier.Name, err)
	}
	table, err := newKindTable(schema)
	if err != nil {
		return kindTable{}, fmt.Errorf("sqlite tier %s: %w", b.tier.Name, err)
	}
	b.tables[kind] = table
	return table, nil
}

// folded are the rows a pass folds in, by partition start, and the highest
// gseq read.
type folded struct {
	rows      map[int64][]query.Row
	watermark int64
	full      bool
}

const batchRows = 1024

var errBatchFull = errors.New("sqlite tier: batch full")

func (b *Builder) fold(ctx context.Context, ref chunklog.StreamRef, after int64) (folded, error) {
	f := folded{rows: map[int64][]query.Row{}, watermark: after}
	keepAfter, retains := b.retainedFrom()
	count := 0
	err := b.options.Reader.ReadCommitted(ctx, ref, after, func(row chunklog.Row) error {
		if count == batchRows {
			return errBatchFull
		}
		count++
		f.watermark = row.Seq.Global
		start := b.start(row.TS)
		if retains && start <= keepAfter {
			return nil
		}
		data, keep, err := b.transform(row)
		if err != nil || !keep {
			return err
		}
		f.rows[start] = append(f.rows[start], record(ref, row, data))
		return nil
	})
	if errors.Is(err, errBatchFull) {
		f.full = true
		return f, nil
	}
	return f, err
}

// transform applies Where and Fields to row: false when Where drops it.
func (b *Builder) transform(row chunklog.Row) (map[string]any, bool, error) {
	data, err := chunklog.DecodeRow(row.Data)
	if err != nil {
		return nil, false, fmt.Errorf("row %s/%d: %w", row.Seq.Node, row.Seq.Local, err)
	}
	if b.where != nil {
		selected, err := b.where.Bool(map[string]any{"row": chunklog.CELValue(data)})
		if err != nil {
			return nil, false, fmt.Errorf("row %s/%d: %w", row.Seq.Node, row.Seq.Local, err)
		}
		if !selected {
			return nil, false, nil
		}
	}
	return b.tier.Fields.Apply(data), true, nil
}

// write builds and uploads each partition rows touch, as generation gen.
func (b *Builder) write(ctx context.Context, gen int64, current Manifest, table kindTable, kind string, rows map[int64][]query.Row) ([]Partition, error) {
	var written []Partition
	for _, start := range slices.Sorted(maps.Keys(rows)) {
		var from string
		if previous, ok := current.partition(start); ok {
			downloaded, err := download(ctx, b.options.Store, b.options.Dir, previous.Key)
			if err != nil {
				return written, err
			}
			from = downloaded
		}
		sealed, err := build(ctx, b.options.Dir, from, table, kind, rows[start])
		if err = errors.Join(err, removeIfExists(from)); err != nil {
			return written, err
		}
		key, err := dbKey(b.options.Prefix, b.tier.Name, start, gen, b.options.Now())
		if err != nil {
			return written, errors.Join(err, removeIfExists(sealed))
		}
		if err := upload(ctx, b.options.Store, sealed, key); err != nil {
			return written, err
		}
		written = append(written, Partition{Start: start, Key: key})
	}
	return written, nil
}

// next is the generation after current with ref folded to watermark and
// written in place of the partitions they replace, less the partitions Retain
// drops; removed are the keys it no longer names.
func (b *Builder) next(current Manifest, ref chunklog.StreamRef, watermark int64, written []Partition) (Manifest, []string) {
	next := Manifest{Tier: b.tier.Name, Gen: current.Gen + 1, Partition: b.tier.Partition, Watermarks: maps.Clone(current.Watermarks)}
	if next.Watermarks == nil {
		next.Watermarks = map[string]int64{}
	}
	next.Watermarks[ref.String()] = watermark
	byStart := map[int64]Partition{}
	for _, partition := range current.Partitions {
		byStart[partition.Start] = partition
	}
	var removed []string
	for _, partition := range written {
		if old, ok := byStart[partition.Start]; ok {
			removed = append(removed, old.Key)
		}
		byStart[partition.Start] = partition
	}
	keepAfter, retains := b.retainedFrom()
	for _, start := range slices.Sorted(maps.Keys(byStart)) {
		if retains && start <= keepAfter {
			removed = append(removed, byStart[start].Key)
			continue
		}
		next.Partitions = append(next.Partitions, byStart[start])
	}
	return next, removed
}

// commit creates next's manifest only if absent, then deletes what it
// replaced. A rival that created it first leaves this pass deleting its own
// uploads and failing with ErrLostRace.
func (b *Builder) commit(ctx context.Context, held lease.Lease, ref chunklog.StreamRef, current, next Manifest, written []Partition, removed []string) error {
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if err := errors.Join(ctx.Err(), held.Err()); err != nil {
		return errors.Join(fmt.Errorf("sqlite tier %s: lease lost before commit: %w", b.tier.Name, err), b.discard(context.WithoutCancel(ctx), written))
	}
	created, err := b.options.Store.PutIfAbsent(ctx, manifestKey(b.options.Prefix, b.tier.Name, next.Gen), bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("sqlite tier %s: commit generation %d: %w", b.tier.Name, next.Gen, err)
	}
	if !created {
		return errors.Join(fmt.Errorf("sqlite tier %s generation %d: %w", b.tier.Name, next.Gen, ErrLostRace), b.discard(ctx, written))
	}
	if current.Gen > 0 {
		removed = append(removed, manifestKey(b.options.Prefix, b.tier.Name, current.Gen))
	}
	for _, key := range removed {
		if err := b.options.Store.Delete(ctx, key); err != nil {
			return err
		}
	}
	added := make([]string, len(written))
	for index, partition := range written {
		added[index] = partition.Key
	}
	if b.options.Events == nil {
		return nil
	}
	return b.options.Events.Publish(ctx, chunklog.Event{Type: chunklog.SQLiteUpdated, Stream: ref, Added: added, Removed: removed, LastGseq: next.Watermarks[ref.String()]})
}

func (b *Builder) discard(ctx context.Context, written []Partition) error {
	var errs []error
	for _, partition := range written {
		errs = append(errs, b.options.Store.Delete(ctx, partition.Key))
	}
	return errors.Join(errs...)
}

// collect deletes manifests below current and dbs current does not name that
// are old enough to be a failed attempt's leftovers.
func (b *Builder) collect(ctx context.Context, current Manifest) error {
	keys, err := b.options.Store.List(ctx, Dir(b.options.Prefix, b.tier.Name))
	if err != nil {
		return err
	}
	named := map[string]bool{manifestKey(b.options.Prefix, b.tier.Name, current.Gen): true}
	for _, partition := range current.Partitions {
		named[partition.Key] = true
	}
	orphanBefore := b.options.Now().Add(-b.options.OrphanAge).UnixNano()
	for _, key := range keys {
		writtenAt, isDB := dbWrittenAt(key)
		stale := strings.HasSuffix(key, manifestSuffix) && key < manifestKey(b.options.Prefix, b.tier.Name, current.Gen)
		orphan := isDB && writtenAt < orphanBefore
		if named[key] || (!stale && !orphan) {
			continue
		}
		if err := b.options.Store.Delete(ctx, key); err != nil {
			return err
		}
	}
	return nil
}
