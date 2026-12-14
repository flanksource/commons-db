package chunklog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/flanksource/commons/logger"

	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/compression"
	"github.com/flanksource/commons-db/recordstore/ndjson"
)

// WriterOptions configure a Writer.
type WriterOptions struct {
	// Local holds the node's rows until they are shipped, and after for
	// LocalRetention. Its seqs number the shipped rows, so a kind whose seqs
	// skip (replacing or compacting rows) is refused. Its streams must live
	// longer than FlushInterval: rows of a stream that expires locally before
	// they are shipped are never shipped.
	Local *ndjson.Backend
	// Schema is the resolver Local was opened with.
	Schema recordstore.SchemaResolver
	// Dir keeps the writer's shipping state; it should sit beside Local's
	// directory and live as long as it.
	Dir string

	Store  Store
	Prefix string
	// Node identifies this writer's rows. Use LocalNode(Dir): the seqs a node
	// ships are numbered from its state, which lives in Dir, so its identity
	// must live and die with Dir too.
	Node string

	// FlushInterval is how often unshipped rows are shipped; FlushBytes
	// caps one interim chunk and ships early once that many bytes wait.
	FlushInterval time.Duration
	FlushBytes    int

	// LocalRetention trims rows from Local once shipped and older than this;
	// zero keeps them.
	LocalRetention time.Duration

	Events Publisher
	Now    func() time.Time
}

// Writer is a recordstore.Backend over a node's local ndjson backend that
// ships every appended row to the store as interim chunks.
//
// A local stream that expires or is deleted and then appended to again
// restarts its local seqs, so the seq a row is shipped with is its local seq
// plus the stream's base: the highest seq shipped of every earlier incarnation.
// Shipped seqs of one node and stream therefore only grow.
type Writer struct {
	*ndjson.Backend
	options WriterOptions

	mu      sync.Mutex
	state   writerState
	marks   map[string][]appendMark
	pending int

	// flushMu serializes shipping, so chunks of a node reach the store in
	// seq order.
	flushMu sync.Mutex
	wake    chan struct{}
	stop    context.CancelFunc
	done    chan struct{}
}

// writerState is what the writer persists.
type writerState struct {
	Node    string                  `json:"node"`
	Streams map[string]*streamState `json:"streams"`
}

// streamState is how far a stream is shipped: its kind, the local incarnation
// (generation) being shipped, the base its local seqs are shipped above, and
// the last local seq of that incarnation shipped.
type streamState struct {
	Kind       string `json:"kind"`
	Generation string `json:"generation,omitempty"`
	Base       int64  `json:"base"`
	Shipped    int64  `json:"shipped"`
}

// appendMark is when the append ending at local seq Last happened: the time
// its rows are shipped with. Marks live in memory; rows appended before a
// restart and not shipped by it are stamped with the time they are shipped.
type appendMark struct {
	Generation string
	Last       int64
	At         int64
}

// NewWriter validates options, restores the shipping state and starts
// shipping in the background until Close.
func NewWriter(options WriterOptions) (*Writer, error) {
	switch {
	case options.Local == nil || options.Schema == nil:
		return nil, errors.New("chunklog: writer needs its local ndjson backend and schema resolver")
	case options.Store == nil:
		return nil, errors.New("chunklog: writer needs a store")
	case options.Dir == "":
		return nil, errors.New("chunklog: writer needs a state directory")
	case options.FlushInterval <= 0 || options.FlushBytes <= 0:
		return nil, errors.New("chunklog: writer needs a positive flush interval and flush bytes")
	case options.LocalRetention < 0:
		return nil, errors.New("chunklog: writer local retention cannot be negative")
	}
	if err := ValidateNode(options.Node); err != nil {
		return nil, err
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	w := &Writer{Backend: options.Local, options: options, marks: map[string][]appendMark{}, wake: make(chan struct{}, 1), done: make(chan struct{})}
	if err := w.loadState(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	w.stop = cancel
	go w.ship(ctx)
	return w, nil
}

func (w *Writer) statePath() string { return filepath.Join(w.options.Dir, "chunklog-writer.json") }

func (w *Writer) loadState() error {
	w.state = writerState{Node: w.options.Node, Streams: map[string]*streamState{}}
	data, err := os.ReadFile(w.statePath())
	if errors.Is(err, os.ErrNotExist) {
		return os.MkdirAll(w.options.Dir, 0o755)
	}
	if err != nil {
		return fmt.Errorf("chunklog: read writer state: %w", err)
	}
	var saved writerState
	if err := json.Unmarshal(data, &saved); err != nil {
		return fmt.Errorf("chunklog: writer state %s: %w", w.statePath(), err)
	}
	if saved.Node != w.options.Node {
		return fmt.Errorf("chunklog: writer state in %s belongs to node %q, not %q: shipped seqs are only unique under the node that numbered them", w.options.Dir, saved.Node, w.options.Node)
	}
	for stream, state := range saved.Streams {
		w.state.Streams[stream] = state
	}
	return nil
}

// saveState persists the state atomically; mu must be held.
func (w *Writer) saveState() error {
	data, err := json.Marshal(w.state)
	if err != nil {
		return err
	}
	temp := w.statePath() + ".tmp"
	file, err := os.OpenFile(temp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("chunklog: open writer state: %w", err)
	}
	if _, err = file.Write(data); err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return errors.Join(fmt.Errorf("chunklog: write writer state: %w", err), os.Remove(temp))
	}
	return os.Rename(temp, w.statePath())
}

// Append stores rows locally and queues them for shipping.
func (w *Writer) Append(ctx context.Context, stream, kind string, rows []recordstore.Row) (recordstore.AppendResult, error) {
	schema, err := w.options.Schema(kind)
	if err != nil {
		return recordstore.AppendResult{}, err
	}
	if err := schema.RefuseSkippedSeqs(); err != nil {
		return recordstore.AppendResult{}, fmt.Errorf("chunklog: %w: a replicated row is identified by its seq", err)
	}
	if err := w.track(stream, kind); err != nil {
		return recordstore.AppendResult{}, err
	}
	result, err := w.Backend.Append(ctx, stream, kind, rows)
	if err != nil {
		return result, err
	}
	meta, err := w.Backend.Meta(ctx, stream)
	if err != nil {
		return result, err
	}
	w.mu.Lock()
	w.marks[stream] = append(w.marks[stream], appendMark{Generation: meta.Generation, Last: result.Window.To, At: w.options.Now().UnixNano()})
	for _, row := range rows {
		w.pending += approxSize(row)
	}
	full := w.pending >= w.options.FlushBytes
	w.mu.Unlock()
	if full {
		select {
		case w.wake <- struct{}{}:
		default:
		}
	}
	return result, nil
}

// track records stream before its first append, so a restart ships it.
func (w *Writer) track(stream, kind string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if known, ok := w.state.Streams[stream]; ok {
		if known.Kind != kind {
			return fmt.Errorf("stream %q holds kind %q, not %q", stream, known.Kind, kind)
		}
		return nil
	}
	w.state.Streams[stream] = &streamState{Kind: kind}
	return w.saveState()
}

func approxSize(row recordstore.Row) int {
	data, _ := json.Marshal(row)
	return len(data)
}

func (w *Writer) ship(ctx context.Context) {
	defer close(w.done)
	ticker := time.NewTicker(w.options.FlushInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-w.wake:
		}
		if err := w.Flush(ctx); err != nil && ctx.Err() == nil {
			logger.Errorf("chunklog writer %s: %v", w.options.Node, err)
		}
	}
}

// Flush ships every unshipped row now.
func (w *Writer) Flush(ctx context.Context) error {
	w.flushMu.Lock()
	defer w.flushMu.Unlock()
	w.mu.Lock()
	streams := make(map[string]string, len(w.state.Streams))
	for stream, state := range w.state.Streams {
		streams[stream] = state.Kind
	}
	w.pending = 0
	w.mu.Unlock()
	var errs []error
	for stream, kind := range streams {
		if err := w.flushStream(ctx, StreamRef{Kind: kind, Stream: stream}); err != nil {
			errs = append(errs, fmt.Errorf("stream %s: %w", stream, err))
		}
	}
	return errors.Join(errs...)
}

func (w *Writer) flushStream(ctx context.Context, ref StreamRef) error {
	meta, err := w.Backend.Meta(ctx, ref.Stream)
	if errors.Is(err, recordstore.ErrNotFound) {
		// Gone locally: its state stays, so a stream recreated later is
		// shipped above what this incarnation shipped.
		return nil
	}
	if err != nil {
		return err
	}
	state, err := w.incarnation(ref.Stream, meta.Generation)
	if err != nil {
		return err
	}
	w.mu.Lock()
	marks := append([]appendMark(nil), w.marks[ref.Stream]...)
	w.mu.Unlock()
	now := w.options.Now().UnixNano()
	var lines []line
	err = w.Backend.Scan(ctx, ref.Stream, state.Shipped, func(seq int64, row recordstore.Row) error {
		encoded, err := json.Marshal(row)
		if err != nil {
			return fmt.Errorf("encode row %d: %w", seq, err)
		}
		lines = append(lines, line{TS: stampOf(marks, meta.Generation, seq, now), Node: w.options.Node, Seq: state.Base + seq, Row: encoded})
		return nil
	})
	if errors.Is(err, recordstore.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	// A stream recreated while it was scanned numbers its rows from one
	// again; ship nothing of it until the next flush takes its generation.
	if latest, err := w.Backend.Meta(ctx, ref.Stream); err != nil || latest.Generation != meta.Generation {
		return err
	}
	for len(lines) > 0 {
		size, count := 0, 0
		for count < len(lines) && (count == 0 || size < w.options.FlushBytes) {
			size += len(lines[count].Row) + 64
			count++
		}
		if err := w.put(ctx, ref, state, lines[:count]); err != nil {
			return err
		}
		lines = lines[count:]
	}
	return w.trimShipped(ctx, ref.Stream, meta, time.Unix(0, now))
}

// incarnation is the state of stream for its local generation, moving the
// base above everything shipped when the generation is new.
func (w *Writer) incarnation(stream, generation string) (streamState, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	state := w.state.Streams[stream]
	if state.Generation == generation {
		return *state, nil
	}
	if state.Generation != "" {
		state.Base += state.Shipped
	}
	state.Generation, state.Shipped = generation, 0
	return *state, w.saveState()
}

// stampOf is the time of the append that stored seq in generation, or now
// when the append happened before this process started.
func stampOf(marks []appendMark, generation string, seq, now int64) int64 {
	for _, mark := range marks {
		if mark.Generation == generation && seq <= mark.Last {
			return mark.At
		}
	}
	return now
}

// put ships lines as one interim chunk, then records them shipped. A crash in
// between ships the same rows again under the same name.
func (w *Writer) put(ctx context.Context, ref StreamRef, state streamState, lines []line) error {
	data, err := encodeLines(compression.None, lines)
	if err != nil {
		return err
	}
	chunk := interimChunk{Node: w.options.Node, FirstSeq: lines[0].Seq, LastSeq: lines[len(lines)-1].Seq, FirstTS: lines[0].TS, LastTS: lines[0].TS}
	for _, l := range lines {
		chunk.FirstTS, chunk.LastTS = min(chunk.FirstTS, l.TS), max(chunk.LastTS, l.TS)
	}
	key := interimKey(w.options.Prefix, ref, chunk)
	if err := w.options.Store.Put(ctx, key, bytes.NewReader(data)); err != nil {
		return err
	}
	shippedLocal := chunk.LastSeq - state.Base
	w.mu.Lock()
	current := w.state.Streams[ref.Stream]
	if current.Generation == state.Generation {
		current.Shipped = shippedLocal
	}
	marks := w.marks[ref.Stream]
	for len(marks) > 0 && (marks[0].Generation != state.Generation || marks[0].Last <= shippedLocal) {
		marks = marks[1:]
	}
	w.marks[ref.Stream] = marks
	err = w.saveState()
	w.mu.Unlock()
	if err != nil {
		return err
	}
	return publish(ctx, w.options.Events, Event{Type: ChunkAdded, Stream: ref, Added: []string{key}, Nodes: map[string]int64{w.options.Node: chunk.LastSeq}})
}

// trimShipped trims the local rows older than LocalRetention once every row of
// the stream is shipped, so an unshipped row is never trimmed.
func (w *Writer) trimShipped(ctx context.Context, stream string, meta recordstore.Meta, scanned time.Time) error {
	if w.options.LocalRetention == 0 {
		return nil
	}
	w.mu.Lock()
	shipped := w.state.Streams[stream].Shipped
	w.mu.Unlock()
	if shipped < meta.HighSeq {
		return nil
	}
	cutoff := w.options.Now().Add(-w.options.LocalRetention)
	if cutoff.After(scanned) {
		cutoff = scanned
	}
	_, err := w.Backend.Trim(ctx, stream, cutoff)
	return err
}

// Close ships what is left, then closes the local backend.
func (w *Writer) Close() error {
	w.stop()
	<-w.done
	err := w.Flush(context.Background())
	return errors.Join(err, w.Backend.Close())
}
