package chunklog

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/flanksource/commons/logger"

	"github.com/flanksource/commons-db/lease"
	"github.com/flanksource/commons-db/recordstore/compression"
)

// errLostRace stops a pass whose commit a rival made first.
var errLostRace = errors.New("chunklog: another compactor committed this stream first")

const defaultMaxPassBytes = 64 << 20

// CompactorOptions configure a compactor.
type CompactorOptions struct {
	// Store must be able to create only if absent, which is what keeps a rival from
	// making the same commit: the lease alone does not, as a compactor can keep
	// working after losing it.
	Store  Store
	Prefix string
	// Node names this compactor in heads and lease holders.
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

	// Interval is how often Run tries a pass.
	Interval time.Duration

	// MaxPassBytes bounds the interim chunks one pass reads of a stream, and so
	// its memory; what is left waits for the next pass. Zero is 64 MiB. A pass
	// always takes at least one chunk.
	MaxPassBytes int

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
	heads   heads
}

// PassResult reports what a pass did.
type PassResult struct {
	Held      bool
	Streams   int
	Sequenced int
	Merged    int
	Expired   int
	Deleted   int
	// Quarantined counts the interim chunks set aside because they cannot be
	// decoded.
	Quarantined int
	// Lost counts the rows that were gone before their node shipped them.
	Lost int64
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
	case options.Expire < 0 || options.MaxPassBytes < 0:
		return nil, errors.New("chunklog: compactor expiry and pass size cannot be negative")
	}
	if err := ValidateNode(options.Node); err != nil {
		return nil, err
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	if options.MaxPassBytes == 0 {
		options.MaxPassBytes = defaultMaxPassBytes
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
	head, err := c.heads.latest(ctx, c.options.Store, c.options.Prefix, ref)
	if err != nil {
		return err
	}
	if err := c.collect(ctx, ref, head, result); err != nil {
		return err
	}
	p := &pass{Compactor: c, held: held, ref: ref, head: head, result: result}
	if err := p.heal(ctx); err != nil {
		return err
	}
	if err := p.sequence(ctx); err != nil {
		return err
	}
	for tier := 1; tier < len(c.tiers); tier++ {
		if err := p.merge(ctx, tier); err != nil {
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
	return p.expire(ctx)
}

// collect deletes what head says no reader needs.
func (c *Compactor) collect(ctx context.Context, ref StreamRef, head StreamHead, result *PassResult) error {
	keys, err := garbage(ctx, c.options.Store, c.options.Prefix, ref, head)
	if err != nil {
		return err
	}
	for _, key := range keys {
		if err := c.options.Store.Delete(ctx, key); err != nil {
			return err
		}
	}
	result.Deleted += len(keys)
	return nil
}

// pass is one compactor pass over one stream: head is the commit it last saw or
// made, which its next commit follows.
type pass struct {
	*Compactor
	held   lease.Lease
	ref    StreamRef
	head   StreamHead
	result *PassResult
}

// heal takes back commit times that are ahead of now, which a compactor whose
// clock was ahead left: every later commit would follow them, and no tier or
// expiry would age the stream until the clock got there. When it is this clock
// that is behind, the writers' clocks say so: no chunk is moved before its rows.
func (p *pass) heal(ctx context.Context) error {
	now := p.options.Now().UTC()
	next := p.head.clone()
	healed := false
	var previous time.Time
	for index := range next.Chunks {
		chunk := &next.Chunks[index]
		if chunk.CommittedTo.After(now) {
			to := latest(now, time.Unix(0, chunk.LastTS).UTC(), previous)
			if to.Before(chunk.CommittedTo) {
				logger.Warnf("chunklog: stream %s: chunk %s was committed at %s, ahead of now; taking it for %s", p.ref, chunk.Key, chunk.CommittedTo, to)
				chunk.CommittedTo, healed = to, true
				if chunk.CommittedFrom.After(to) {
					chunk.CommittedFrom = to
				}
			}
		}
		previous = chunk.CommittedTo
	}
	if !healed {
		return nil
	}
	return p.commit(ctx, next, nil)
}

func latest(times ...time.Time) time.Time {
	var out time.Time
	for _, t := range times {
		if t.After(out) {
			out = t
		}
	}
	return out
}

// interim is what a pass read of the chunks ready to sequence: per node the rows
// not yet sequenced and the highest seq of its chunks, and the keys read.
type interim struct {
	queues  map[string][]line
	high    map[string]int64
	inputs  []string
	corrupt []string
}

// sequence folds the interim chunks ready to sequence into the first tier, in
// one commit. A node's chunks are taken in local seq order. The nodes' rows are
// merged by writer time, then node, then seq, and numbered on from the last
// gseq; dropped rows leave their gseq as a gap.
func (p *pass) sequence(ctx context.Context) error {
	v, err := loadView(ctx, p.options.Store, &p.heads, p.options.Prefix, p.ref)
	if err != nil {
		return err
	}
	if v.head.N != p.head.N {
		return errLostRace
	}
	in, err := p.readInterim(ctx, v)
	if err != nil || len(in.inputs) == 0 {
		return err
	}
	p.reportLost(v, in)
	now := p.committedAt()
	next := p.head.clone()
	batch := outputBatch{}
	for {
		node, ok := nextQueue(in.queues)
		if !ok {
			break
		}
		l := in.queues[node][0]
		in.queues[node] = in.queues[node][1:]
		next.LastGseq++
		l.Gseq = next.LastGseq
		next.Nodes[node] = NodeMark{Seq: l.Seq, Gseq: l.Gseq}
		kept, keep, err := p.tiers[0].transform(l, now)
		batch.note(err)
		batch.add(l.Gseq, kept, keep)
		if p.tiers[0].TargetBytes > 0 && batch.bytes >= p.tiers[0].TargetBytes {
			batch.cut()
		}
	}
	batch.cut()
	batch.report(p.ref, 1)
	for node, high := range in.high {
		// The last of them can be in a chunk set aside, which gave no gseq.
		next.Nodes[node] = NodeMark{Seq: high, Gseq: next.LastGseq}
	}
	written, rows, err := p.writeParts(ctx, &next, batch.parts, now)
	if err != nil {
		return err
	}
	if err := p.commit(ctx, next, written); err != nil {
		return err
	}
	p.result.Sequenced += rows
	p.result.Quarantined += len(in.corrupt)
	announce(ctx, p.options.Events, Event{Type: Compacted, Stream: p.ref, Tier: 1, Added: written, Removed: in.inputs, LastGseq: next.LastGseq, Nodes: next.NodeSeqs()})
	return p.remove(ctx, in.inputs)
}

// writeParts uploads parts as first tier chunks of next, and returns their keys and
// how many rows they hold.
func (p *pass) writeParts(ctx context.Context, next *StreamHead, parts []outputPart, now time.Time) (written []string, rows int, err error) {
	for _, part := range parts {
		chunk := part.chunk(1)
		chunk.CommittedFrom, chunk.CommittedTo = now, now
		if err := p.write(ctx, &chunk, part.lines); err != nil {
			return nil, 0, errors.Join(err, p.discard(ctx, written))
		}
		written = append(written, chunk.Key)
		next.Chunks = append(next.Chunks, chunk)
		rows += part.rows
	}
	return written, rows, nil
}

// reportLost logs the rows of v that were gone before they were shipped, once
// the chunks behind them are about to be sequenced.
func (p *pass) reportLost(v view, in interim) {
	for _, lost := range v.Lost {
		if slices.Contains(in.inputs, lost.FoundAtT0) {
			logger.Errorf("chunklog: stream %s: rows %d to %d of node %s were lost before it shipped them", p.ref, lost.From, lost.To, lost.Node)
			p.result.Lost += lost.To - lost.From + 1
		}
	}
}

// committedAt is now, or just after the last commit when the clock (or a new
// compactor's clock) is behind it, so commit times only grow with gseq.
func (p *pass) committedAt() time.Time {
	now := p.options.Now().UTC()
	if n := len(p.head.Chunks); n > 0 && !now.After(p.head.Chunks[n-1].CommittedTo) {
		return p.head.Chunks[n-1].CommittedTo.Add(time.Nanosecond)
	}
	return now
}

// readInterim reads v's interim chunks, earliest first and each node's in seq
// order, until they reach MaxPassBytes. A chunk that cannot be decoded is copied
// aside, and its rows passed over.
func (p *pass) readInterim(ctx context.Context, v view) (interim, error) {
	in := interim{queues: map[string][]line{}, high: map[string]int64{}}
	waiting := v.interimByNode()
	for size := 0; len(waiting) > 0 && (size == 0 || size < p.options.MaxPassBytes); {
		node := earliest(waiting)
		chunk := waiting[node][0]
		if waiting[node] = waiting[node][1:]; len(waiting[node]) == 0 {
			delete(waiting, node)
		}
		data, err := read(ctx, p.options.Store, chunk.Key)
		if err != nil {
			return in, err
		}
		size += len(data) + 1
		high := max(p.head.Nodes[node].Seq, in.high[node])
		lines, err := decodeLines(chunk.Key, data)
		if err == nil && slices.ContainsFunc(lines, func(l line) bool { return l.Node != node }) {
			err = fmt.Errorf("%w %s: it holds rows of another node", errCorrupt, chunk.Key)
		}
		if err != nil {
			logger.Errorf("chunklog: stream %s: setting aside rows %d to %d of node %s: %v", p.ref, chunk.FirstSeq, chunk.LastSeq, node, err)
			if err := p.options.Store.Put(ctx, quarantineKey(p.options.Prefix, p.ref, chunk.Key), bytes.NewReader(data)); err != nil {
				return in, err
			}
			in.corrupt = append(in.corrupt, chunk.Key)
		} else {
			for _, l := range lines {
				if l.Seq > high {
					in.queues[node] = append(in.queues[node], l)
					high = l.Seq
				}
			}
		}
		in.high[node] = max(high, chunk.LastSeq)
		in.inputs = append(in.inputs, chunk.Key)
	}
	return in, nil
}

// earliest is the node whose next chunk has the earliest rows.
func earliest(waiting map[string][]interimChunk) string {
	return slices.MinFunc(slices.Collect(maps.Keys(waiting)), func(a, b string) int {
		return cmp.Or(cmp.Compare(waiting[a][0].FirstTS, waiting[b][0].FirstTS), strings.Compare(a, b))
	})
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

// merge folds the chunks of the tier before into one chunk per ended window, a
// commit each.
func (p *pass) merge(ctx context.Context, tier int) error {
	config := p.tiers[tier]
	cutoff := p.options.Now().Add(-config.After)
	var groups [][]Chunk
	for _, chunk := range p.head.Chunks {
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
			groups = append(groups, []Chunk{chunk})
		}
	}
	for _, group := range groups {
		if err := p.mergeGroup(ctx, tier, group); err != nil {
			return err
		}
	}
	return nil
}

func sameWindow(a, b Chunk, window time.Duration) bool {
	return a.CommittedTo.Truncate(window).Equal(b.CommittedTo.Truncate(window))
}

func (p *pass) mergeGroup(ctx context.Context, tier int, group []Chunk) error {
	now := p.options.Now()
	first, last := group[0], group[len(group)-1]
	part := outputPart{first: first.FirstGseq, last: last.LastGseq}
	batch := outputBatch{}
	var inputs []string
	for _, input := range group {
		data, err := read(ctx, p.options.Store, input.Key)
		if err != nil {
			return err
		}
		lines, err := decodeLines(input.Key, data)
		if err != nil {
			return err
		}
		for _, l := range lines {
			kept, keep, err := p.tiers[tier].transform(l, now)
			batch.note(err)
			if keep {
				part.add(kept)
			}
		}
		inputs = append(inputs, input.Key)
	}
	batch.report(p.ref, tier+1)
	merged := part.chunk(tier + 1)
	merged.CommittedFrom, merged.CommittedTo = first.CommittedFrom, last.CommittedTo
	if err := p.write(ctx, &merged, part.lines); err != nil {
		return err
	}
	next := p.head.clone()
	at := slices.IndexFunc(next.Chunks, func(chunk Chunk) bool { return chunk.Key == first.Key })
	next.Chunks = slices.Replace(next.Chunks, at, at+len(group), merged)
	if err := p.commit(ctx, next, []string{merged.Key}); err != nil {
		return err
	}
	p.result.Merged += part.rows
	announce(ctx, p.options.Events, Event{Type: Compacted, Stream: p.ref, Tier: tier + 1, Added: []string{merged.Key}, Removed: inputs, LastGseq: next.LastGseq, Nodes: next.NodeSeqs()})
	return p.remove(ctx, inputs)
}

// expire removes the chunks committed before the expiry and raises the floor to
// where they end. A node whose every row expired is forgotten, unless it has
// interim chunks left that its mark says are sequenced.
func (p *pass) expire(ctx context.Context) error {
	cutoff := p.options.Now().Add(-p.options.Expire)
	next := p.head.clone()
	var removed []string
	rows := 0
	for len(next.Chunks) > 0 && next.Chunks[0].CommittedTo.Before(cutoff) {
		chunk := next.Chunks[0]
		next.Chunks, next.FloorGseq = next.Chunks[1:], chunk.LastGseq
		removed = append(removed, chunk.Key)
		rows += chunk.Rows
	}
	if len(removed) == 0 {
		return nil
	}
	keys, err := p.options.Store.List(ctx, interimPrefix(p.options.Prefix, p.ref))
	if err != nil {
		return err
	}
	shipping := map[string]bool{}
	for _, key := range keys {
		if chunk, ok := parseInterim(key); ok {
			shipping[chunk.Node] = true
		}
	}
	maps.DeleteFunc(next.Nodes, func(node string, mark NodeMark) bool { return mark.Gseq <= next.FloorGseq && !shipping[node] })
	if err := p.commit(ctx, next, nil); err != nil {
		return err
	}
	p.result.Expired += rows
	announce(ctx, p.options.Events, Event{Type: Compacted, Stream: p.ref, Removed: removed, LastGseq: next.LastGseq, Nodes: next.NodeSeqs()})
	return p.remove(ctx, removed)
}

// write uploads lines as chunk, for the next commit to name.
func (p *pass) write(ctx context.Context, chunk *Chunk, lines []line) error {
	data, err := encodeLines(compression.Zstd, lines)
	if err != nil {
		return err
	}
	chunk.Bytes = int64(len(data))
	chunk.Key = tierChunkKey(p.options.Prefix, p.ref, *chunk, p.head.N+1, p.options.Node)
	return p.options.Store.Put(ctx, chunk.Key, bytes.NewReader(data))
}

// commit makes next the stream's head, naming the chunks written for it. When a
// rival committed first it deletes them and returns errLostRace. When it cannot
// be told whether the commit was made they stay: a later pass deletes them once
// another commit has their place.
func (p *pass) commit(ctx context.Context, next StreamHead, written []string) error {
	next.N, next.Compactor, next.Token = p.head.N+1, p.options.Node, rand.Text()
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if err := errors.Join(ctx.Err(), p.held.Err()); err != nil {
		return errors.Join(fmt.Errorf("chunklog: lease lost before commit: %w", err), p.discard(ctx, written))
	}
	key := headKey(p.options.Prefix, p.ref, next.N)
	created, err := Commit(ctx, p.options.Store, key, data)
	if errors.Is(err, ErrConditionalUnsupported) {
		return errors.Join(err, p.discard(ctx, written))
	}
	if err != nil {
		return err
	}
	if !created {
		return errors.Join(errLostRace, p.discard(ctx, written))
	}
	// Old heads are deleted, so this name can be free because rivals went past
	// it: then this is no commit at all.
	heads, err := p.options.Store.List(ctx, headPrefix(p.options.Prefix, p.ref))
	if err != nil {
		return err
	}
	if heads[len(heads)-1] > key {
		return errors.Join(errLostRace, p.discard(ctx, append(slices.Clone(written), key)))
	}
	p.head = next
	p.heads.put(p.ref, next)
	return p.remove(ctx, slices.DeleteFunc(heads, func(other string) bool { return other >= key }))
}

// discard deletes uploads no commit names, also when ctx ended.
func (p *pass) discard(ctx context.Context, keys []string) error {
	return p.remove(context.WithoutCancel(ctx), keys)
}

func (c *Compactor) remove(ctx context.Context, keys []string) error {
	for _, key := range keys {
		if err := c.options.Store.Delete(ctx, key); err != nil {
			return err
		}
	}
	return nil
}

// outputBatch collects lines into parts, each a contiguous gseq range: a part
// covers from the gseq after the previous part's last through its own last
// line's gseq, dropped rows included, so parts tile the range they cover.
type outputBatch struct {
	parts   []outputPart
	current outputPart
	bytes   int
	open    bool

	// failures are the rows a tier could not be applied to, and failure the first.
	failures int
	failure  error
}

type outputPart struct {
	first, last     int64
	firstTS, lastTS int64
	lines           []line
	rows            int
}

func (b *outputBatch) add(gseq int64, l line, keep bool) {
	if !b.open {
		b.current, b.bytes, b.open = outputPart{first: gseq}, 0, true
	}
	b.current.last = gseq
	if keep {
		b.current.add(l)
		b.bytes += len(l.Row) + 64
	}
}

// cut closes the open part.
func (b *outputBatch) cut() {
	if b.open {
		b.parts = append(b.parts, b.current)
		b.open = false
	}
}

func (b *outputBatch) note(err error) {
	if err == nil {
		return
	}
	if b.failures++; b.failure == nil {
		b.failure = err
	}
}

// report logs the rows kept because tier could not be applied to them.
func (b *outputBatch) report(ref StreamRef, tier int) {
	if b.failures > 0 {
		logger.Errorf("chunklog: stream %s: tier %d could not be applied to %d rows, which are kept: first %v", ref, tier, b.failures, b.failure)
	}
}

func (p *outputPart) add(l line) {
	if p.rows == 0 || l.TS < p.firstTS {
		p.firstTS = l.TS
	}
	p.lastTS = max(p.lastTS, l.TS)
	p.lines = append(p.lines, l)
	p.rows++
}

// chunk is the part as a chunk of tier, without its key, size and commit times.
func (p outputPart) chunk(tier int) Chunk {
	return Chunk{Tier: tier, FirstGseq: p.first, LastGseq: p.last, Rows: p.rows, FirstTS: p.firstTS, LastTS: p.lastTS}
}
