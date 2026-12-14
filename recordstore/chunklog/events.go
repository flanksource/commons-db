package chunklog

import (
	"context"
	"errors"
	"sync"
)

// EventType says what changed in the store.
type EventType string

const (
	// ChunkAdded: a writer shipped an interim chunk.
	ChunkAdded EventType = "chunk-added"
	// Compacted: a compactor committed chunks (Added) superseding or
	// expiring others (Removed).
	Compacted EventType = "compacted"
	// SQLiteUpdated: a sqlite tier uploaded a new partition generation.
	SQLiteUpdated EventType = "sqlite-updated"
)

// Event announces a change to one stream. Listeners treat it as a hint to
// re-read: the store stays the record, so a lost event delays a reader but
// never misleads it.
type Event struct {
	Type     EventType        `json:"type"`
	Stream   StreamRef        `json:"stream"`
	Tier     int              `json:"tier"`
	Added    []string         `json:"added,omitempty"`
	Removed  []string         `json:"removed,omitempty"`
	LastGseq int64            `json:"lastGseq,omitempty"`
	Nodes    map[string]int64 `json:"nodes,omitempty"`
}

// Publisher announces events.
type Publisher interface {
	Publish(ctx context.Context, event Event) error
}

// Subscriber calls ready once delivery is active, then delivers events until ctx ends.
type Subscriber interface {
	Subscribe(ctx context.Context, fn func(Event), ready func()) error
}

// StartSubscription waits for registration (including any polling baseline)
// before the caller takes its first snapshot. Cancel ctx to stop delivery.
func StartSubscription(ctx context.Context, events Subscriber, fn func(Event)) (<-chan error, error) {
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		err := events.Subscribe(ctx, fn, func() { close(ready) })
		if err == nil && ctx.Err() == nil {
			err = errors.New("chunklog: event subscription ended")
		}
		done <- err
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case err := <-done:
		return nil, err
	case <-ready:
		return done, nil
	}
}

// Bus delivers events within one process, to every subscriber. A slow
// subscriber drops events rather than stalling the publisher; events are
// hints, so it catches up at its next read.
type Bus struct {
	mu          sync.Mutex
	subscribers map[chan Event]struct{}
}

// NewBus returns an empty bus.
func NewBus() *Bus { return &Bus{subscribers: map[chan Event]struct{}{}} }

func (b *Bus) Publish(_ context.Context, event Event) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.subscribers {
		select {
		case ch <- event:
		default:
		}
	}
	return nil
}

func (b *Bus) Subscribe(ctx context.Context, fn func(Event), ready func()) error {
	ch := make(chan Event, 256)
	b.mu.Lock()
	b.subscribers[ch] = struct{}{}
	b.mu.Unlock()
	ready()
	defer func() {
		b.mu.Lock()
		delete(b.subscribers, ch)
		b.mu.Unlock()
	}()
	for {
		select {
		case <-ctx.Done():
			return nil
		case event := <-ch:
			if ctx.Err() != nil {
				return nil
			}
			fn(event)
		}
	}
}

func publish(ctx context.Context, publisher Publisher, event Event) error {
	if publisher == nil {
		return nil
	}
	return publisher.Publish(ctx, event)
}
