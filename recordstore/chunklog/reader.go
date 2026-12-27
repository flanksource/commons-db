package chunklog

import (
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/flanksource/commons-db/recordstore"
)

// ReaderOptions configure a Reader.
type ReaderOptions struct {
	Store  Store
	Prefix string

	// Events wakes a tail when a stream changes; PollInterval re-reads it
	// when no event comes. A tail needs at least one of them.
	Events       Subscriber
	PollInterval time.Duration

	// CacheBytes bounds the decoded chunks kept in memory; chunks are
	// immutable, so a cached one is never stale. Zero is 64 MiB.
	CacheBytes int
}

// Row is one row as a reader delivers it.
type Row struct {
	Seq  Seq
	TS   time.Time
	Data json.RawMessage
}

// Reader reads streams from the store: compacted rows in gseq order, then
// the rows not yet compacted, merged by writer time, node and local seq.
type Reader struct {
	options   ReaderOptions
	manifests manifests
	chunks    chunkCache
}

// NewReader validates options.
func NewReader(options ReaderOptions) (*Reader, error) {
	if options.Store == nil {
		return nil, errors.New("chunklog: reader needs a store")
	}
	if options.PollInterval < 0 {
		return nil, errors.New("chunklog: reader poll interval cannot be negative")
	}
	if options.CacheBytes == 0 {
		options.CacheBytes = 64 << 20
	}
	return &Reader{options: options, chunks: chunkCache{limit: options.CacheBytes, entries: map[string]*list.Element{}, order: list.New()}}, nil
}

// readAttempts bounds how often one Read re-lists a stream whose chunks a
// compactor replaced while it read them.
const readAttempts = 8

// Read calls fn with every row after cursor, then returns the cursor after the
// last one. fn is given the cursor as it stands after its row; it is valid
// until fn returns, so a caller keeping it takes a Clone. A cursor behind a
// range expiry removed fails with recordstore.ErrPageCursorExpired.
func (r *Reader) Read(ctx context.Context, ref StreamRef, cursor Cursor, fn func(Row, *Cursor) error) (Cursor, error) {
	if err := ref.validate(); err != nil {
		return cursor, err
	}
	cursor = cursor.Clone()
	for attempt := 0; attempt < readAttempts; attempt++ {
		v, err := loadView(ctx, r.options.Store, &r.manifests, r.options.Prefix, ref)
		if err != nil {
			return cursor, err
		}
		if (cursor.Gseq > 0 || len(cursor.Pending) > 0) && cursor.Gseq < v.FloorGseq {
			return cursor, fmt.Errorf("stream %s: cursor at gseq %d is behind the expired range ending at %d: %w", ref, cursor.Gseq, v.FloorGseq, recordstore.ErrPageCursorExpired)
		}
		err = r.readCommitted(ctx, v, &cursor, fn)
		if err == nil {
			cursor.Gseq = max(cursor.Gseq, v.LastGseq)
			cursor.collapse(v.Nodes)
			err = r.readInterim(ctx, v, &cursor, fn)
		}
		if !errors.Is(err, ErrNotFound) {
			return cursor, err
		}
	}
	return cursor, fmt.Errorf("stream %s: chunks kept changing while read %d times", ref, readAttempts)
}

// Head is how far a stream is compacted.
type Head struct {
	// LastGseq is the highest gseq ever committed; FloorGseq the highest
	// expiry removed.
	LastGseq  int64
	FloorGseq int64
	// Nodes is, per node, the highest seq sequenced: every row of the node at
	// or below it has a gseq, or was dropped by a tier.
	Nodes map[string]int64
}

// Head reads how far ref is compacted.
func (r *Reader) Head(ctx context.Context, ref StreamRef) (Head, error) {
	if err := ref.validate(); err != nil {
		return Head{}, err
	}
	v, err := loadView(ctx, r.options.Store, &r.manifests, r.options.Prefix, ref)
	if err != nil {
		return Head{}, err
	}
	return Head{LastGseq: v.LastGseq, FloorGseq: v.FloorGseq, Nodes: v.Nodes}, nil
}

// ReadCommitted calls fn with every compacted row after afterGseq, in gseq
// order, and none of the rows not yet compacted: what a consumer folding rows
// by gseq (a sqlite tier, a live store filling in gseqs) reads.
func (r *Reader) ReadCommitted(ctx context.Context, ref StreamRef, afterGseq int64, fn func(Row) error) error {
	if err := ref.validate(); err != nil {
		return err
	}
	cursor := Cursor{Gseq: afterGseq}
	for attempt := 0; attempt < readAttempts; attempt++ {
		v, err := loadView(ctx, r.options.Store, &r.manifests, r.options.Prefix, ref)
		if err != nil {
			return err
		}
		if cursor.Gseq > 0 && cursor.Gseq < v.FloorGseq {
			return fmt.Errorf("stream %s: gseq %d is behind the expired range ending at %d: %w", ref, cursor.Gseq, v.FloorGseq, recordstore.ErrPageCursorExpired)
		}
		err = r.readCommitted(ctx, v, &cursor, func(row Row, _ *Cursor) error { return fn(row) })
		if !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return fmt.Errorf("stream %s: chunks kept changing while read %d times", ref, readAttempts)
}

// Streams lists every stream with an object in the store.
func (r *Reader) Streams(ctx context.Context) ([]StreamRef, error) {
	return listStreams(ctx, r.options.Store, r.options.Prefix)
}

func (r *Reader) readCommitted(ctx context.Context, v view, cursor *Cursor, fn func(Row, *Cursor) error) error {
	for _, chunk := range v.Chunks {
		if chunk.LastGseq <= cursor.Gseq {
			continue
		}
		lines, err := r.lines(ctx, chunk.Chunk)
		if err != nil {
			return err
		}
		for _, l := range lines {
			// A merge committed late can still have rows that expired.
			if l.Gseq <= max(cursor.Gseq, v.FloorGseq) {
				continue
			}
			cursor.Gseq = l.Gseq
			if cursor.delivered(l.Node, l.Seq) {
				continue
			}
			if err := fn(Row{Seq: Seq{Global: l.Gseq, Node: l.Node, Local: l.Seq}, TS: time.Unix(0, l.TS).UTC(), Data: l.Row}, cursor); err != nil {
				return err
			}
		}
		// Rows dropped at the end of a chunk still leave their gseqs behind.
		cursor.Gseq = max(cursor.Gseq, chunk.LastGseq)
	}
	return nil
}

func (r *Reader) readInterim(ctx context.Context, v view, cursor *Cursor, fn func(Row, *Cursor) error) error {
	var pending []line
	for node, chunks := range v.interimByNode() {
		after := max(v.Nodes[node], cursor.Pending[node])
		for _, chunk := range chunks {
			if chunk.LastSeq <= after {
				continue
			}
			lines, err := r.lines(ctx, chunk.Key)
			if err != nil {
				return err
			}
			for _, l := range lines {
				if l.Seq > after {
					pending = append(pending, l)
					after = l.Seq
				}
			}
		}
	}
	slices.SortFunc(pending, func(a, b line) int {
		if a.before(b) {
			return -1
		}
		if b.before(a) {
			return 1
		}
		return 0
	})
	for _, l := range pending {
		if cursor.Pending == nil {
			cursor.Pending = map[string]int64{}
		}
		cursor.Pending[l.Node] = l.Seq
		if err := fn(Row{Seq: Seq{Node: l.Node, Local: l.Seq}, TS: time.Unix(0, l.TS).UTC(), Data: l.Row}, cursor); err != nil {
			return err
		}
	}
	return nil
}

// Tail reads stream from cursor and keeps reading as it changes, until ctx
// ends or fn fails.
func (r *Reader) Tail(ctx context.Context, ref StreamRef, cursor Cursor, fn func(Row, *Cursor) error) error {
	if r.options.Events == nil && r.options.PollInterval == 0 {
		return errors.New("chunklog: a tail needs events or a poll interval")
	}
	changed := make(chan struct{}, 1)
	var failed <-chan error
	if r.options.Events != nil {
		subscribed, cancel := context.WithCancel(ctx)
		defer cancel()
		var err error
		failed, err = StartSubscription(subscribed, r.options.Events, func(event Event) {
			if event.Stream == ref {
				select {
				case changed <- struct{}{}:
				default:
				}
			}
		})
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return err
		}
	}
	var poll <-chan time.Time
	if r.options.PollInterval > 0 {
		ticker := time.NewTicker(r.options.PollInterval)
		defer ticker.Stop()
		poll = ticker.C
	}
	for {
		var err error
		if cursor, err = r.Read(ctx, ref, cursor, fn); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case err := <-failed:
			if ctx.Err() != nil {
				return nil
			}
			return err
		case <-changed:
		case <-poll:
		}
	}
}

// lines are the decoded lines of key, from the cache when it holds them.
func (r *Reader) lines(ctx context.Context, key string) ([]line, error) {
	if lines, ok := r.chunks.get(key); ok {
		return lines, nil
	}
	data, err := read(ctx, r.options.Store, key)
	if err != nil {
		return nil, err
	}
	lines, err := decodeLines(key, data)
	if err != nil {
		return nil, err
	}
	r.chunks.put(key, lines)
	return lines, nil
}

// Forget drops keys from the reader's caches: what a Compacted event removed.
func (r *Reader) Forget(keys ...string) {
	r.manifests.forget(keys...)
	r.chunks.forget(keys...)
}

// chunkCache keeps decoded chunks, least recently used evicted first.
type chunkCache struct {
	mu      sync.Mutex
	limit   int
	size    int
	entries map[string]*list.Element
	order   *list.List
}

type cachedChunk struct {
	key   string
	lines []line
	size  int
}

func (c *chunkCache) get(key string) ([]line, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	element, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	c.order.MoveToFront(element)
	return element.Value.(*cachedChunk).lines, true
}

func (c *chunkCache) put(key string, lines []line) {
	size := 0
	for _, l := range lines {
		size += len(l.Row) + len(l.Node) + 48
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if size > c.limit {
		return
	}
	if _, ok := c.entries[key]; ok {
		return
	}
	c.entries[key] = c.order.PushFront(&cachedChunk{key: key, lines: lines, size: size})
	c.size += size
	for c.size > c.limit {
		c.evict(c.order.Back())
	}
}

func (c *chunkCache) forget(keys ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, key := range keys {
		if element, ok := c.entries[key]; ok {
			c.evict(element)
		}
	}
}

func (c *chunkCache) evict(element *list.Element) {
	cached := element.Value.(*cachedChunk)
	c.order.Remove(element)
	delete(c.entries, cached.key)
	c.size -= cached.size
}
