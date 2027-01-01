// Package peerevents carries chunklog events between hosts that share only an
// object store. The hosts elect one of themselves by a lease in the store; the
// lease says where it listens, and the others announce their events to it and
// hear everyone's from it.
//
// Only hints cross the wire, object keys and never rows, and nothing depends on
// them: while the elected host is gone or cannot be reached, events are dropped
// and readers find changes at their next poll, so give them a poll interval.
package peerevents

import (
	"context"
	"errors"
	"time"

	"github.com/flanksource/commons/logger"

	"github.com/flanksource/commons-db/lease"
	"github.com/flanksource/commons-db/lease/objectstore"
	"github.com/flanksource/commons-db/recordstore/chunklog"
)

// DefaultKey is the lease the hosts elect by.
const DefaultKey = "events"

const (
	// queued is how many events wait to be announced before more are dropped.
	queued       = 1024
	startWait    = 5 * time.Second
	minReconnect = 100 * time.Millisecond
	maxReconnect = 10 * time.Second
)

// Options configure a Node.
type Options struct {
	// Server is what the node serves while it is elected.
	Server *Server
	// Lease elects, and finds the elected. It must announce Server.Announcement.
	Lease *objectstore.Locker
	// Key is the lease elected by; empty is DefaultKey.
	Key string
	// Holder names this node in the lease.
	Holder string
}

// Node is this host's part in the exchange: a Publisher and a Subscriber of
// every host's events.
type Node struct {
	options Options
	queue   chan chunklog.Event
	stop    context.CancelFunc
	done    chan struct{}
}

var (
	_ chunklog.Publisher  = (*Node)(nil)
	_ chunklog.Subscriber = (*Node)(nil)
)

// New joins the exchange until Close.
func New(options Options) (*Node, error) {
	if options.Server == nil || options.Lease == nil || options.Holder == "" {
		return nil, errors.New("peerevents: a server, a lease and a holder name are required")
	}
	if options.Key == "" {
		options.Key = DefaultKey
	}
	ctx, cancel := context.WithCancel(context.Background())
	n := &Node{options: options, queue: make(chan chunklog.Event, queued), stop: cancel, done: make(chan struct{})}
	sent := make(chan struct{})
	go func() {
		defer close(sent)
		n.send(ctx)
	}()
	go func() {
		defer close(n.done)
		n.campaign(ctx)
		<-sent
	}()
	return n, nil
}

// Close leaves the exchange, giving up the lease if it is held. The server is the
// caller's to close.
func (n *Node) Close() error {
	n.stop()
	<-n.done
	return nil
}

// campaign holds the lease whenever it can, and serves while it does.
func (n *Node) campaign(ctx context.Context) {
	lock := n.options.Lease.Mutex(n.options.Key, lease.LockOptions{Holder: n.options.Holder})
	for wait := minReconnect; ctx.Err() == nil; {
		held, err := lock.Lock(ctx)
		if err != nil {
			if ctx.Err() == nil {
				logger.Warnf("peerevents: wait for the lease: %v", err)
				pause(ctx, wait)
				wait = min(wait*2, maxReconnect)
			}
			continue
		}
		wait = minReconnect
		n.options.Server.serve()
		select {
		case <-ctx.Done():
		case <-held.Done():
			logger.Warnf("peerevents: %v", held.Err())
		}
		n.options.Server.retire()
		if err := held.Unlock(context.WithoutCancel(ctx)); err != nil {
			logger.Warnf("peerevents: release the lease: %v", err)
		}
	}
}

func pause(ctx context.Context, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

// Publish queues event for the elected host. It never waits: with the queue full
// the event is dropped.
func (n *Node) Publish(_ context.Context, event chunklog.Event) error {
	select {
	case n.queue <- event:
		return nil
	default:
		return errors.New("peerevents: too many events are waiting to be announced")
	}
}

// send announces queued events, as many at once as are waiting.
func (n *Node) send(ctx context.Context) {
	var target *peer
	for {
		var events []chunklog.Event
		select {
		case <-ctx.Done():
			return
		case event := <-n.queue:
			events = append(events, event)
		}
		for len(n.queue) > 0 && len(events) < maxAnnounced {
			events = append(events, <-n.queue)
		}
		// The elected host may have changed since the last announcement.
		for range 2 {
			var err error
			if target == nil {
				target, err = n.find(ctx)
			}
			if err == nil {
				err = target.announce(ctx, events)
			}
			if err == nil {
				break
			}
			target.close()
			target = nil
			logger.Debugf("peerevents: announce %d events: %v", len(events), err)
		}
	}
}

// find is the elected host, at the first of its endpoints that answers.
func (n *Node) find(ctx context.Context) (*peer, error) {
	pointer, found, err := n.options.Lease.Pointer(ctx, n.options.Key)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, errors.New("no host is elected")
	}
	return reach(ctx, pointer.Announcement)
}

// Subscribe delivers every host's events until ctx ends. It is ready once it is
// connected to the elected host, or after a few seconds without one. Each time
// it connects again it delivers a Missed event.
func (n *Node) Subscribe(ctx context.Context, fn func(chunklog.Event), ready func()) error {
	deadline := time.Now().Add(startWait)
	started := false
	start := func() {
		if !started {
			started = true
			ready()
		}
	}
	for wait := minReconnect; ctx.Err() == nil; {
		target, err := n.find(ctx)
		if err == nil {
			err = target.listen(ctx, func() {
				wait = minReconnect
				if started {
					fn(chunklog.Event{Type: chunklog.Missed})
				}
				start()
			}, fn)
			target.close()
		}
		if ctx.Err() != nil {
			return nil
		}
		logger.Debugf("peerevents: listen: %v", err)
		if !started && time.Now().After(deadline) {
			logger.Warnf("peerevents: no events until a host is elected and reached: %v", err)
			start()
		}
		pause(ctx, wait)
		if wait = min(wait*2, maxReconnect); !started {
			wait = min(wait, time.Second)
		}
	}
	return nil
}
