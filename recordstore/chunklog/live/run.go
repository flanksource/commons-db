package live

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/flanksource/commons-db/recordstore/chunklog"
)

// Run refreshes refs once, then each ref again when events announce a change
// to it, and every ref each pollInterval, until ctx ends. It needs events, a
// poll interval or both; it stops at the first failed refresh or subscription.
func (s *Store) Run(ctx context.Context, refs []chunklog.StreamRef, events chunklog.Subscriber, pollInterval time.Duration) error {
	if events == nil && pollInterval <= 0 {
		return errors.New("chunklog live: run needs events or a positive poll interval")
	}
	changes := newChangeSet(refs)
	var failed <-chan error
	if events != nil {
		subscribed, cancel := context.WithCancel(ctx)
		defer cancel()
		var err error
		failed, err = chunklog.StartSubscription(subscribed, events, changes.mark)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return err
		}
	}
	if err := s.refreshAll(ctx, refs); err != nil {
		if ctx.Err() != nil {
			return nil
		}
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
			err = s.refreshAll(ctx, changes.take())
		case <-poll:
			err = s.refreshAll(ctx, refs)
		}
		if err != nil && ctx.Err() == nil {
			return err
		}
	}
}

func (s *Store) refreshAll(ctx context.Context, refs []chunklog.StreamRef) error {
	for _, ref := range refs {
		if err := s.Refresh(ctx, ref); err != nil {
			return err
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
	if !c.watched[event.Stream] {
		return
	}
	c.mu.Lock()
	c.dirty[event.Stream] = true
	c.mu.Unlock()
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
