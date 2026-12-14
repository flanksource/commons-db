package chunklog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/flanksource/commons/logger"

	"github.com/flanksource/commons-db/lease"
	"github.com/flanksource/commons-db/recordstore/compression"
)

// Fencing says how a compactor keeps a rival from committing the same gseqs.
type Fencing string

const (
	// Conditional commits each manifest with Store.PutIfAbsent: of two
	// compactors racing for a gseq range exactly one commits. The default.
	Conditional Fencing = "conditional"
	// LeaseOnly trusts the lease alone, for a store that cannot create only
	// if absent. A compactor that keeps working after losing its lease can then
	// commit gseqs a successor commits too.
	LeaseOnly Fencing = "lease-only"
)

// errLostRace stops a pass whose commit a rival made first.
var errLostRace = errors.New("chunklog: another compactor committed this range first")

// CompactorOptions configure a compactor.
type CompactorOptions struct {
	Store  Store
	Prefix string
	// Node names this compactor in manifests and lease holders.
	Node string

	Tiers []Tier
	// Expire removes the ranges committed longer ago than this; zero keeps
	// them.
	Expire time.Duration

	// Lease elects the one compactor that works at a time: any commons-db
	// lease backend (file, kubernetes, redis, sqlserver). LeaseKey is the
	// key all compactors of Prefix share.
	Lease    lease.Locker
	LeaseKey string
	Fencing  Fencing

	// Interval is how often Run tries a pass.
	Interval time.Duration
	// OrphanAge is how old a tier chunk without a manifest must be before it
	// is taken for the leftovers of a failed commit and deleted; it must
	// exceed the longest a commit can take. Zero is ten minutes.
	OrphanAge time.Duration

	// Hooks run for every stream after it is compacted, while the lease is
	// held: a sqlite tier folding the new rows in is one. A hook commits what
	// it writes so that a rival compactor cannot commit the same, or checks
	// held.Err() before it does.
	Hooks []PassHook

	Events Publisher
	Now    func() time.Time
}

// PassHook is extra work a compactor pass does on one stream, under its lease.
type PassHook func(ctx context.Context, held lease.Lease, ref StreamRef) error

// Compactor sequences, merges and ages the chunks of every stream under Prefix.
type Compactor struct {
	options CompactorOptions
	tiers   []compiledTier
	cache   manifests
}

// PassResult reports what a pass did.
type PassResult struct {
	Held      bool
	Streams   int
	Sequenced int
	Merged    int
	Expired   int
	Deleted   int
}

// NewCompactor validates options.
func NewCompactor(ctx context.Context, options CompactorOptions) (*Compactor, error) {
	switch {
	case options.Store == nil:
		return nil, errors.New("chunklog: compactor needs a store")
	case options.Lease == nil || options.LeaseKey == "":
		return nil, errors.New("chunklog: compactor needs a lease and a lease key")
	case options.Interval <= 0:
		return nil, errors.New("chunklog: compactor needs a positive interval")
	case options.Expire < 0:
		return nil, errors.New("chunklog: compactor expiry cannot be negative")
	}
	if err := ValidateNode(options.Node); err != nil {
		return nil, err
	}
	switch options.Fencing {
	case "":
		options.Fencing = Conditional
	case Conditional, LeaseOnly:
	default:
		return nil, fmt.Errorf("chunklog: fencing %q must be %q or %q", options.Fencing, Conditional, LeaseOnly)
	}
	if options.OrphanAge == 0 {
		options.OrphanAge = 10 * time.Minute
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	tiers, err := compileTiers(ctx, options.Tiers)
	if err != nil {
		return nil, err
	}
	return &Compactor{options: options, tiers: tiers}, nil
}

// Run passes every Interval until ctx ends. A failed pass is logged and the
// next one retries it: the store is left as a committed state either way.
func (c *Compactor) Run(ctx context.Context) error {
	ticker := time.NewTicker(c.options.Interval)
	defer ticker.Stop()
	for {
		if _, err := c.Pass(ctx); err != nil && ctx.Err() == nil {
			logger.Errorf("chunklog compactor %s: %v", c.options.Node, err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// Pass compacts every stream once, if this compactor wins the lease; one that
// does not returns a result with Held false.
func (c *Compactor) Pass(ctx context.Context) (PassResult, error) {
	held, ok, err := c.options.Lease.Mutex(c.options.LeaseKey, lease.LockOptions{Holder: c.options.Node}).TryLock(ctx)
	if err != nil {
		return PassResult{}, fmt.Errorf("chunklog: take compactor lease: %w", err)
	}
	if !ok {
		return PassResult{}, nil
	}
	passCtx, cancel := context.WithCancel(ctx)
	go func() {
		select {
		case <-held.Done():
			cancel()
		case <-passCtx.Done():
		}
	}()
	result, err := c.pass(passCtx, held)
	cancel()
	return result, errors.Join(err, held.Unlock(context.WithoutCancel(ctx)))
}

func (c *Compactor) pass(ctx context.Context, held lease.Lease) (PassResult, error) {
	result := PassResult{Held: true}
	refs, err := listStreams(ctx, c.options.Store, c.options.Prefix)
	if err != nil {
		return result, err
	}
	var errs []error
	for _, ref := range refs {
		if err := c.stream(ctx, held, ref, &result); err != nil {
			if errors.Is(err, errLostRace) || held.Err() != nil {
				return result, errors.Join(err, held.Err())
			}
			errs = append(errs, fmt.Errorf("stream %s: %w", ref, err))
		}
		result.Streams++
	}
	return result, errors.Join(errs...)
}

func (c *Compactor) stream(ctx context.Context, held lease.Lease, ref StreamRef, result *PassResult) error {
	v, err := loadView(ctx, c.options.Store, &c.cache, c.options.Prefix, ref)
	if err != nil {
		return err
	}
	if err := c.collect(ctx, v, result); err != nil {
		return err
	}
	sequenced, err := c.sequence(ctx, held, v)
	result.Sequenced += sequenced
	if err != nil {
		return err
	}
	for tier := 1; tier < len(c.tiers); tier++ {
		if v, err = loadView(ctx, c.options.Store, &c.cache, c.options.Prefix, ref); err != nil {
			return err
		}
		merged, err := c.merge(ctx, held, v, tier)
		result.Merged += merged
		if err != nil {
			return err
		}
	}
	for _, hook := range c.options.Hooks {
		if err := hook(ctx, held, ref); err != nil {
			return err
		}
	}
	if c.options.Expire == 0 {
		return nil
	}
	if v, err = loadView(ctx, c.options.Store, &c.cache, c.options.Prefix, ref); err != nil {
		return err
	}
	expired, err := c.expire(ctx, v)
	result.Expired += expired
	return err
}

// collect deletes what the view says no reader needs: superseded keys, fully
// sequenced interim chunks, old floors and uncommitted chunks old enough to
// be a failed commit's leftovers.
func (c *Compactor) collect(ctx context.Context, v view, result *PassResult) error {
	garbage := v.Garbage
	orphanBefore := c.options.Now().Add(-c.options.OrphanAge).UnixNano()
	for key, gen := range v.Uncommitted {
		if gen < orphanBefore {
			garbage = append(garbage, key)
		}
	}
	for _, key := range garbage {
		if err := c.options.Store.Delete(ctx, key); err != nil {
			return err
		}
	}
	c.cache.forget(garbage...)
	result.Deleted += len(garbage)
	return nil
}

// sequence folds the interim chunks ready to sequence into the first tier.
// A node's chunks are taken in local seq order while they continue its
// sequenced rows; a gap waits for the chunk that fills it. The nodes'
// rows are merged by writer time, then node, then seq, and numbered on from
// the last committed gseq; dropped rows leave their gseq as a gap.
func (c *Compactor) sequence(ctx context.Context, held lease.Lease, v view) (int, error) {
	queues, inputs, err := c.readyInterim(ctx, v)
	if err != nil || len(inputs) == 0 {
		return 0, err
	}
	now := c.committedAt(v)
	nodes := maps.Clone(v.Nodes)
	next := v.LastGseq + 1
	var batch outputBatch
	for {
		node, ok := nextQueue(queues)
		if !ok {
			break
		}
		l := queues[node][0]
		queues[node] = queues[node][1:]
		l.Gseq, next = next, next+1
		nodes[node] = l.Seq
		kept, keep, err := c.tiers[0].transform(l, now)
		if err != nil {
			return 0, err
		}
		batch.add(l.Gseq, kept, keep)
		if c.tiers[0].TargetBytes > 0 && batch.bytes >= c.tiers[0].TargetBytes {
			batch.cut(nodes)
		}
	}
	batch.cut(nodes)
	committed := 0
	var added []string
	for index, part := range batch.parts {
		manifest := Manifest{Tier: 1, CommittedFrom: now, CommittedTo: now, Nodes: part.nodes}
		// Inputs ride on the last part: until it commits, the parts before
		// it say through their Nodes which rows are sequenced, so a pass cut
		// short neither loses nor repeats a row.
		if index == len(batch.parts)-1 {
			manifest.Inputs = inputs
		}
		if err := c.commit(ctx, held, v.ref, &manifest, part); err != nil {
			return committed, err
		}
		committed += part.rows
		added = append(added, manifest.Chunk)
	}
	err = publish(ctx, c.options.Events, Event{Type: Compacted, Stream: v.ref, Tier: 1, Added: added, Removed: inputs, LastGseq: next - 1, Nodes: nodes})
	return committed, errors.Join(err, c.cleanupInputs(ctx, inputs))
}

// committedAt is now, or just after the last commit when the clock (or a new
// compactor's clock) is behind it, so commit times only grow with gseq.
func (c *Compactor) committedAt(v view) time.Time {
	now := c.options.Now().UTC()
	for _, chunk := range v.Chunks {
		if !now.After(chunk.CommittedTo) {
			now = chunk.CommittedTo.Add(time.Nanosecond)
		}
	}
	return now
}

// readyInterim reads the interim chunks continuing each node's sequenced
// rows, as per-node queues of the rows not yet sequenced, and the keys read.
func (c *Compactor) readyInterim(ctx context.Context, v view) (map[string][]line, []string, error) {
	queues := map[string][]line{}
	var inputs []string
	for node, chunks := range v.interimByNode() {
		high := v.Nodes[node]
		for _, chunk := range chunks {
			if chunk.FirstSeq > high+1 {
				break
			}
			data, err := read(ctx, c.options.Store, chunk.Key)
			if err != nil {
				return nil, nil, err
			}
			lines, err := decodeLines(chunk.Key, data)
			if err != nil {
				return nil, nil, err
			}
			for _, l := range lines {
				if l.Node != node {
					return nil, nil, fmt.Errorf("chunk %s holds a row of node %q", chunk.Key, l.Node)
				}
				if l.Seq > high {
					queues[node] = append(queues[node], l)
					high = l.Seq
				}
			}
			inputs = append(inputs, chunk.Key)
		}
	}
	return queues, inputs, nil
}

// nextQueue is the node whose head row comes first in merge order.
func nextQueue(queues map[string][]line) (string, bool) {
	var (
		best  string
		found bool
	)
	for node, queue := range queues {
		if len(queue) == 0 {
			continue
		}
		if !found || queue[0].before(queues[best][0]) {
			best, found = node, true
		}
	}
	return best, found
}

// merge folds the tier-1 chunks of each ended window into one tier chunk.
func (c *Compactor) merge(ctx context.Context, held lease.Lease, v view, tier int) (int, error) {
	config := c.tiers[tier]
	cutoff := c.options.Now().Add(-config.After)
	var groups [][]Manifest
	for _, chunk := range v.Chunks {
		if chunk.Tier != tier {
			continue
		}
		windowEnd := chunk.CommittedTo.Truncate(config.Window).Add(config.Window)
		if windowEnd.After(cutoff) {
			break
		}
		if n := len(groups); n > 0 && sameWindow(groups[n-1][0], chunk, config.Window) {
			groups[n-1] = append(groups[n-1], chunk)
		} else {
			groups = append(groups, []Manifest{chunk})
		}
	}
	merged := 0
	for _, group := range groups {
		rows, err := c.mergeGroup(ctx, held, v, tier, group)
		merged += rows
		if err != nil {
			return merged, err
		}
	}
	return merged, nil
}

func sameWindow(a, b Manifest, window time.Duration) bool {
	return a.CommittedTo.Truncate(window).Equal(b.CommittedTo.Truncate(window))
}

func (c *Compactor) mergeGroup(ctx context.Context, held lease.Lease, v view, tier int, group []Manifest) (int, error) {
	now := c.options.Now()
	manifest := Manifest{Tier: tier + 1, Nodes: map[string]int64{}, CommittedFrom: group[0].CommittedFrom, CommittedTo: group[len(group)-1].CommittedTo}
	var batch outputBatch
	for _, input := range group {
		data, err := read(ctx, c.options.Store, input.Chunk)
		if err != nil {
			return 0, err
		}
		lines, err := decodeLines(input.Chunk, data)
		if err != nil {
			return 0, err
		}
		for _, l := range lines {
			kept, keep, err := c.tiers[tier].transform(l, now)
			if err != nil {
				return 0, err
			}
			batch.add(l.Gseq, kept, keep)
		}
		for node, seq := range input.Nodes {
			manifest.Nodes[node] = max(manifest.Nodes[node], seq)
		}
		manifest.Inputs = append(manifest.Inputs, input.Chunk)
	}
	batch.cut(nil)
	part := batch.whole(group[0].FirstGseq, group[len(group)-1].LastGseq)
	if err := c.commit(ctx, held, v.ref, &manifest, part); err != nil {
		return 0, err
	}
	err := publish(ctx, c.options.Events, Event{Type: Compacted, Stream: v.ref, Tier: tier + 1, Added: []string{manifest.Chunk}, Removed: manifest.Inputs, LastGseq: manifest.LastGseq})
	return part.rows, errors.Join(err, c.cleanupInputs(ctx, manifest.Inputs))
}

// expire removes the chunks committed before the expiry, after recording the
// floor they reach.
func (c *Compactor) expire(ctx context.Context, v view) (int, error) {
	cutoff := c.options.Now().Add(-c.options.Expire)
	var doomed []Manifest
	for _, chunk := range v.Chunks {
		if !chunk.CommittedTo.Before(cutoff) {
			break
		}
		doomed = append(doomed, chunk)
	}
	if len(doomed) == 0 {
		return 0, nil
	}
	last := doomed[len(doomed)-1]
	f := floor{Gseq: last.LastGseq, Nodes: last.Nodes}
	data, err := json.Marshal(f)
	if err != nil {
		return 0, err
	}
	// A floor already at this gseq says the same; either way it is there.
	if _, err := c.putIfAbsent(ctx, floorKey(c.options.Prefix, v.ref, f.Gseq), data); err != nil {
		return 0, err
	}
	var removed []string
	rows := 0
	for _, chunk := range doomed {
		// Keep the immutable manifest as a fence against delayed creates.
		removed = append(removed, chunk.Chunk)
		rows += chunk.Rows
	}
	err = publish(ctx, c.options.Events, Event{Type: Compacted, Stream: v.ref, Removed: removed, LastGseq: v.LastGseq})
	return rows, errors.Join(err, c.cleanupInputs(ctx, removed))
}

// commit writes part's chunk, then its manifest only if absent. A commit a
// rival made first deletes this one's chunk and returns errLostRace.
func (c *Compactor) commit(ctx context.Context, held lease.Lease, ref StreamRef, manifest *Manifest, part outputPart) error {
	data, err := encodeLines(compression.Zstd, part.lines)
	if err != nil {
		return err
	}
	gen := c.options.Now().UnixNano()
	manifest.FirstGseq, manifest.LastGseq = part.first, part.last
	manifest.Rows, manifest.Bytes, manifest.Compactor = len(part.lines), int64(len(data)), c.options.Node
	manifest.FirstTS, manifest.LastTS = part.firstTS, part.lastTS
	manifest.Chunk = tierChunkKey(c.options.Prefix, ref, manifest.Tier, part.first, part.last, gen, c.options.Node)
	if err := c.options.Store.Put(ctx, manifest.Chunk, bytes.NewReader(data)); err != nil {
		return err
	}
	if err := errors.Join(ctx.Err(), held.Err()); err != nil {
		return errors.Join(fmt.Errorf("chunklog: lease lost before commit: %w", err), c.options.Store.Delete(context.WithoutCancel(ctx), manifest.Chunk))
	}
	encoded, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	key := manifestKey(c.options.Prefix, ref, manifest.Tier, manifest.FirstGseq)
	created, err := c.putIfAbsent(ctx, key, encoded)
	if err != nil {
		return err
	}
	if !created {
		return errors.Join(errLostRace, c.options.Store.Delete(ctx, manifest.Chunk))
	}
	return nil
}

func (c *Compactor) cleanupInputs(ctx context.Context, inputs []string) error {
	for _, input := range inputs {
		if err := c.options.Store.Delete(ctx, input); err != nil {
			return err
		}
	}
	return nil
}

// putIfAbsent creates key only if absent; with LeaseOnly fencing, a store that
// cannot is written unconditionally.
func (c *Compactor) putIfAbsent(ctx context.Context, key string, data []byte) (bool, error) {
	created, err := c.options.Store.PutIfAbsent(ctx, key, bytes.NewReader(data))
	switch {
	case errors.Is(err, ErrConditionalUnsupported) && c.options.Fencing == LeaseOnly:
		return true, c.options.Store.Put(ctx, key, bytes.NewReader(data))
	case errors.Is(err, ErrConditionalUnsupported):
		return false, fmt.Errorf("%w; set Fencing to %q to rely on the lease alone", err, LeaseOnly)
	}
	return created, err
}

// outputBatch collects lines into parts, each a contiguous gseq range: a part
// covers from the gseq after the previous part's last through its own last
// line's gseq, dropped rows included, so parts tile the range they cover.
type outputBatch struct {
	parts   []outputPart
	current outputPart
	bytes   int
	open    bool
}

type outputPart struct {
	first, last     int64
	firstTS, lastTS int64
	lines           []line
	rows            int
	nodes           map[string]int64
}

func (b *outputBatch) add(gseq int64, l line, keep bool) {
	if !b.open {
		b.current, b.bytes, b.open = outputPart{first: gseq}, 0, true
	}
	b.current.last = gseq
	if !keep {
		return
	}
	if b.current.rows == 0 || l.TS < b.current.firstTS {
		b.current.firstTS = l.TS
	}
	b.current.lastTS = max(b.current.lastTS, l.TS)
	b.current.lines = append(b.current.lines, l)
	b.current.rows++
	b.bytes += len(l.Row) + 64
}

// cut closes the open part; nodes is, per node, the highest local seq
// sequenced up to its end.
func (b *outputBatch) cut(nodes map[string]int64) {
	if b.open {
		b.current.nodes = maps.Clone(nodes)
		b.parts = append(b.parts, b.current)
		b.open = false
	}
}

// whole is every part as one, covering first..last.
func (b *outputBatch) whole(first, last int64) outputPart {
	out := outputPart{first: first, last: last}
	for _, part := range b.parts {
		if out.rows == 0 || (part.rows > 0 && part.firstTS < out.firstTS) {
			out.firstTS = part.firstTS
		}
		out.lastTS = max(out.lastTS, part.lastTS)
		out.lines = append(out.lines, part.lines...)
		out.rows += part.rows
	}
	return out
}
