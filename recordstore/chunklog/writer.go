package chunklog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/flanksource/commons/logger"

	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/owner"
)

// Ack is what an append waits for before it returns.
type Ack int

const (
	// AckReplicated waits until the rows are in the store, so losing this host
	// loses none of them.
	AckReplicated Ack = iota
	// AckLocal waits until the rows are on this host's disk. They are shipped
	// within FlushInterval, and lost if the disk is lost before.
	AckLocal
)

// ErrUnreplicated reports rows an append stored locally but could not ship, or
// not before its context ended. They ship later, so appending them again stores
// them twice unless their kind has a key.
var ErrUnreplicated = errors.New("rows are stored locally but not replicated yet")

// Local is the store that keeps a node's rows until they are shipped.
type Local interface {
	recordstore.Backend
	recordstore.StreamLister
}

// Ownership is the election between the processes that share a Local, which
// *owner.Store is.
type Ownership interface {
	Role() owner.Role
	OnRole(func(owner.Role))
	Handle(action string, handler owner.Handler) (remove func())
	Ask(ctx context.Context, action string, request, response any) error
}

// WriterOptions configure a Writer.
type WriterOptions struct {
	// Local holds the node's rows until they are shipped, and after for
	// LocalRetention. Its seqs number the shipped rows, so a kind whose seqs
	// skip (replacing or compacting rows) is refused, and its streams are not
	// shipped. Every other stream in it is. Its streams must live longer than it
	// can take to ship them: rows that expire locally first are lost.
	Local Local
	// Schema is the resolver Local was opened with.
	Schema recordstore.SchemaResolver
	// Ownership elects the process that ships when several share Local and Dir.
	// The others append through it and wait for it to ship their rows. The caller
	// closes the writer before its store. Nil means that Local is this process's
	// alone: the writer then closes it, and fails with owner.ErrLocked when
	// another writer holds Dir.
	Ownership Ownership
	// Dir keeps the writer's shipping state; it should sit beside Local's
	// files and live as long as them.
	Dir string

	Store  Store
	Prefix string
	// Node identifies this writer's rows. Use LocalNode(Dir): the seqs a node
	// ships are numbered from its state, which lives in Dir, so its identity
	// must live and die with Dir too.
	Node string

	// Ack says what an append of a kind waits for; nil is AckReplicated for all.
	// AckDelay is how long the first append waiting for a stream to ship waits
	// for others to share its upload; zero is 50ms.
	Ack      func(kind string) Ack
	AckDelay time.Duration

	// FlushInterval is how often unshipped rows are shipped; FlushBytes
	// caps one interim chunk and ships early once that many bytes wait.
	FlushInterval time.Duration
	FlushBytes    int
	// Parallel is how many streams ship at once; zero is 8.
	Parallel int

	// LocalRetention trims rows from Local once shipped and older than this;
	// zero keeps them.
	LocalRetention time.Duration

	// CloseTimeout bounds shipping what is left in Close; zero is 30 seconds.
	// Rows it does not reach stay local and ship when the writer opens again.
	CloseTimeout time.Duration

	Events Publisher
	Now    func() time.Time
}

const (
	writerFile          = "chunklog-writer"
	defaultAckDelay     = 50 * time.Millisecond
	defaultParallel     = 8
	defaultCloseTimeout = 30 * time.Second
)

// Writer is a recordstore.Backend over a node's local store that ships every
// appended row to the object store as interim chunks.
//
// A local stream that expires or is deleted and then appended to again
// restarts its local seqs, so the seq a row is shipped with is its local seq
// plus the stream's base: the highest seq shipped of every earlier incarnation.
// Shipped seqs of one node and stream therefore only grow.
type Writer struct {
	Local
	options WriterOptions

	// shipping is set while this process holds Dir, and release lets go of it.
	// Only then does it ship and keep state.
	shipping atomic.Bool
	release  func() error

	mu      sync.Mutex
	state   writerState
	marks   map[string][]appendMark
	flights map[string]*flight
	pending int

	saveMu       sync.Mutex
	version      int64
	savedVersion int64

	// streams serializes shipping one stream, so its chunks reach the store in
	// seq order, and slots bounds how many ship at once.
	streams recordstore.StreamLocks
	slots   chan struct{}

	wake     chan struct{}
	life     context.Context
	stop     context.CancelFunc
	running  sync.WaitGroup
	unhandle func()
}

// appendMark is when the append ending at local seq Last happened: the time
// its rows are shipped with. Marks live in memory; rows appended before a
// restart, or by another process, are stamped with the time they are shipped.
type appendMark struct {
	Generation string
	Last       int64
	At         int64
}

func (o *WriterOptions) normalize() error {
	switch {
	case o.Local == nil || o.Schema == nil:
		return errors.New("chunklog: writer needs its local backend and schema resolver")
	case o.Store == nil:
		return errors.New("chunklog: writer needs a store")
	case o.Dir == "":
		return errors.New("chunklog: writer needs a state directory")
	case o.FlushInterval <= 0 || o.FlushBytes <= 0:
		return errors.New("chunklog: writer needs a positive flush interval and flush bytes")
	case o.LocalRetention < 0 || o.CloseTimeout < 0 || o.AckDelay < 0 || o.Parallel < 0:
		return errors.New("chunklog: writer local retention, close timeout, ack delay and parallelism cannot be negative")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Ack == nil {
		o.Ack = func(string) Ack { return AckReplicated }
	}
	if o.AckDelay == 0 {
		o.AckDelay = defaultAckDelay
	}
	if o.Parallel == 0 {
		o.Parallel = defaultParallel
	}
	if o.CloseTimeout == 0 {
		o.CloseTimeout = defaultCloseTimeout
	}
	return ValidateNode(o.Node)
}

// NewWriter validates options, restores the shipping state and starts
// shipping in the background until Close. With an Ownership it starts shipping
// once this process is the owner.
func NewWriter(options WriterOptions) (*Writer, error) {
	if err := options.normalize(); err != nil {
		return nil, err
	}
	w := &Writer{
		Local: options.Local, options: options, marks: map[string][]appendMark{}, flights: map[string]*flight{},
		slots: make(chan struct{}, options.Parallel), wake: make(chan struct{}, 1), unhandle: func() {},
	}
	w.life, w.stop = context.WithCancel(context.Background())
	if options.Ownership == nil {
		if err := w.takeDir(w.life); err != nil {
			w.stop()
			return nil, err
		}
	} else {
		options.Ownership.OnRole(func(owner.Role) { w.poke() })
		w.unhandle = options.Ownership.Handle(shippedAction, w.answerShipped)
		w.poke()
	}
	w.running.Go(w.run)
	return w, nil
}

// Append stores rows locally and waits for what Ack says. With an error that is
// ErrUnreplicated its result still says what was stored. A row skipped because
// its key is stored is waited for too: its first append may not have shipped.
func (w *Writer) Append(ctx context.Context, stream, kind string, rows []recordstore.Row) (recordstore.AppendResult, error) {
	schema, err := w.options.Schema(kind)
	if err != nil {
		return recordstore.AppendResult{}, err
	}
	if err := schema.RefuseSkippedSeqs(); err != nil {
		return recordstore.AppendResult{}, fmt.Errorf("chunklog: %w: a replicated row is identified by its seq", err)
	}
	result, err := w.Local.Append(ctx, stream, kind, rows)
	if err != nil {
		return result, err
	}
	meta, err := w.Meta(ctx, stream)
	if err != nil {
		return result, err
	}
	w.remember(meta, result.Window, rows)
	if w.options.Ack(kind) == AckLocal {
		if syncer, ok := w.Local.(recordstore.Syncer); ok {
			return result, syncer.Sync(ctx, stream)
		}
		return result, nil
	}
	through := position{Stream: stream, Generation: meta.Generation, Seq: result.Window.To}
	if result.Skipped > 0 {
		through.Seq = meta.HighSeq
	}
	return result, w.replicate(ctx, through)
}

// remember notes when rows were appended, for the process that ships them, and
// wakes it once FlushBytes wait.
func (w *Writer) remember(meta recordstore.Meta, window recordstore.Window, rows []recordstore.Row) {
	if !w.shipping.Load() || window.Len() == 0 {
		return
	}
	w.mu.Lock()
	w.marks[meta.Stream] = append(w.marks[meta.Stream], appendMark{Generation: meta.Generation, Last: window.To, At: w.options.Now().UnixNano()})
	for _, row := range rows {
		w.pending += approxSize(row)
	}
	full := w.pending >= w.options.FlushBytes
	w.mu.Unlock()
	if full {
		w.poke()
	}
}

func approxSize(row recordstore.Row) int {
	data, _ := json.Marshal(row)
	return len(data)
}

// Reopen resumes a sealed stream, if the local store can.
func (w *Writer) Reopen(ctx context.Context, stream, generation string) error {
	reopener, ok := w.Local.(recordstore.Reopener)
	if !ok {
		return fmt.Errorf("stream %q: reopen: %w", stream, recordstore.ErrUnsupported)
	}
	return reopener.Reopen(ctx, stream, generation)
}

func (w *Writer) poke() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// run ships every FlushInterval and when woken, once this process may.
func (w *Writer) run() {
	ticker := time.NewTicker(w.options.FlushInterval)
	defer ticker.Stop()
	for {
		var retry <-chan time.Time
		if !w.shipping.Load() && w.options.Ownership.Role() == owner.RoleOwner {
			// The owner before may still be letting go of Dir.
			if err := w.takeDir(w.life); err != nil {
				if !errors.Is(err, owner.ErrLocked) {
					logger.Errorf("chunklog writer %s: %v", w.options.Node, err)
				}
				retry = time.After(takeDirRetry)
			}
		}
		select {
		case <-w.life.Done():
			return
		case <-retry:
			continue
		case <-ticker.C:
		case <-w.wake:
		}
		if w.shipping.Load() {
			if err := w.shipAll(w.life); err != nil && w.life.Err() == nil {
				logger.Errorf("chunklog writer %s: %v", w.options.Node, err)
			}
		}
	}
}

// Close ships what is left within CloseTimeout and lets go of Dir, and closes
// the local store unless it is shared. Its error says when rows were left
// unshipped. A process that is not the owner has nothing to ship.
func (w *Writer) Close() error {
	w.unhandle()
	// Under mu, so a shipment is either waited for or not started.
	w.mu.Lock()
	w.stop()
	w.mu.Unlock()
	w.running.Wait()
	var errs []error
	if w.shipping.Load() {
		ctx, cancel := context.WithTimeout(context.Background(), w.options.CloseTimeout)
		defer cancel()
		errs = append(errs, w.shipAll(ctx))
		w.shipping.Store(false)
		errs = append(errs, w.release())
	}
	if w.options.Ownership == nil {
		errs = append(errs, w.Local.Close())
	}
	return errors.Join(errs...)
}
