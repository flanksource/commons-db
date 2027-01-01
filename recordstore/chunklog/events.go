package chunklog

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/flanksource/commons/logger"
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
	// Missed: events of any stream may not have been delivered. It names no
	// stream; a listener reads every one it follows again.
	Missed EventType = "missed"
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

// Subscription is what StartSubscription follows.
type Subscription struct {
	Events Subscriber
	// Event is called with each event.
	Event func(Event)
	// Resumed is called once delivery is active again after it broke: events
	// were missed, so the caller must read again.
	Resumed func()
	// Retry is how long a broken subscription is tried again.
	Retry Retry
}

// StartSubscription waits for registration (including any polling baseline)
// before the caller takes its first snapshot. Cancel ctx to stop delivery. A
// subscription that cannot be registered at first is an error; one that breaks
// later is registered again, and only when that fails for too long is the error
// sent.
func StartSubscription(ctx context.Context, subscription Subscription) (<-chan error, error) {
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- subscription.run(ctx, ready) }()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case err := <-done:
		return nil, err
	case <-ready:
		return done, nil
	}
}

func (s Subscription) run(ctx context.Context, ready chan struct{}) error {
	retry := s.Retry
	registered := false
	for {
		var since time.Time
		err := s.Events.Subscribe(ctx, s.Event, func() {
			since = time.Now()
			if registered {
				s.Resumed()
				return
			}
			registered = true
			close(ready)
		})
		if ctx.Err() != nil {
			return nil
		}
		if err == nil {
			err = errors.New("chunklog: event subscription ended")
		}
		if !registered {
			return err
		}
		if !since.IsZero() && time.Since(since) > maxRetryWait {
			retry.Succeeded()
		}
		if err := retry.Wait(ctx, err); err != nil {
			return err
		}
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

// announce publishes event if there is a publisher. Events are hints, so one
// that cannot be published is logged, and never fails the work it is about.
func announce(ctx context.Context, publisher Publisher, event Event) {
	if publisher == nil {
		return
	}
	if err := publisher.Publish(ctx, event); err != nil {
		logger.Warnf("chunklog: announce %s of %s: %v", event.Type, event.Stream, err)
	}
}
