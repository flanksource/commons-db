package live

import (
	"context"
	"errors"
	"maps"
	"sync"
	"time"

	"github.com/flanksource/commons-db/recordstore/chunklog"
)

// Run refreshes refs once, then each ref again when events announce a change
// to it, and every ref each pollInterval, until ctx ends. It needs events, a
// poll interval or both. It fails when events cannot be subscribed to at first,
// or when refreshes or the subscription later fail for RetryFor.
func (s *Store) Run(ctx context.Context, refs []chunklog.StreamRef, events chunklog.Subscriber, pollInterval time.Duration) error {
	if events == nil && pollInterval <= 0 {
		return errors.New("chunklog live: run needs events or a positive poll interval")
	}
	changes := newChangeSet(refs)
	retry := chunklog.Retry{Name: "chunklog live", For: s.options.RetryFor}
	var failed <-chan error
	if events != nil {
		subscribed, cancel := context.WithCancel(ctx)
		defer cancel()
		var err error
		failed, err = chunklog.StartSubscription(subscribed, chunklog.Subscription{Events: events, Event: changes.mark, Resumed: changes.markAll, Retry: retry})
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return err
		}
	}
	if err := s.refreshAll(ctx, refs, &retry); err != nil {
		return err
	}
	var poll <-chan time.Time
	if pollInterval > 0 {
		ticker := time.NewTicker(pollInterval)
		defer ticker.Stop()
		poll = ticker.C
	}
	for {
		var err error
		select {
		case <-ctx.Done():
			return nil
		case err = <-failed:
		case <-changes.wake:
			err = s.refreshAll(ctx, changes.take(), &retry)
		case <-poll:
			err = s.refreshAll(ctx, refs, &retry)
		}
		if err != nil && ctx.Err() == nil {
			return err
		}
	}
}

// refreshAll refreshes each ref, again while it fails until retry gives up. It
// returns nil when ctx ends.
func (s *Store) refreshAll(ctx context.Context, refs []chunklog.StreamRef, retry *chunklog.Retry) error {
	for _, ref := range refs {
		for ctx.Err() == nil {
			err := s.Refresh(ctx, ref)
			if err == nil {
				retry.Succeeded()
				break
			}
			if err := retry.Wait(ctx, err); err != nil {
				return err
			}
		}
	}
	return nil
}

// changeSet collects the watched refs events announced since the last take.
type changeSet struct {
	mu      sync.Mutex
	watched map[chunklog.StreamRef]bool
	dirty   map[chunklog.StreamRef]bool
	wake    chan struct{}
}

func newChangeSet(refs []chunklog.StreamRef) *changeSet {
	c := &changeSet{watched: map[chunklog.StreamRef]bool{}, dirty: map[chunklog.StreamRef]bool{}, wake: make(chan struct{}, 1)}
	for _, ref := range refs {
		c.watched[ref] = true
	}
	return c
}

func (c *changeSet) mark(event chunklog.Event) {
	if event.Type == chunklog.Missed {
		c.markAll()
		return
	}
	if !c.watched[event.Stream] {
		return
	}
	c.mu.Lock()
	c.dirty[event.Stream] = true
	c.mu.Unlock()
	c.signal()
}

func (c *changeSet) markAll() {
	c.mu.Lock()
	maps.Copy(c.dirty, c.watched)
	c.mu.Unlock()
	c.signal()
}

func (c *changeSet) signal() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *changeSet) take() []chunklog.StreamRef {
	c.mu.Lock()
	defer c.mu.Unlock()
	refs := make([]chunklog.StreamRef, 0, len(c.dirty))
	for ref := range c.dirty {
		refs = append(refs, ref)
	}
	clear(c.dirty)
	return refs
}
