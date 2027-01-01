package chunklog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/flanksource/commons-db/recordstore"
)

const (
	// shippedAction asks the process that ships to ship a stream through a row.
	shippedAction = "chunklog.shipped"

	// shippedPoll is how often a process that cannot reach the one that ships
	// looks at the state that one leaves in Dir.
	shippedPoll = 50 * time.Millisecond
)

// position is a row of one incarnation of a local stream.
type position struct {
	Stream     string `json:"stream"`
	Generation string `json:"generation"`
	Seq        int64  `json:"seq"`
}

// shippedAnswer is the answer to shippedAction: with neither field set the row is
// still on its way.
type shippedAnswer struct {
	Shipped bool   `json:"shipped"`
	Error   string `json:"error,omitempty"`
}

// flight is one shipment of a stream, shared by the appends waiting for it.
type flight struct {
	done chan struct{}
	err  error
}

// replicate waits until the row at p and those before it are in the store.
func (w *Writer) replicate(ctx context.Context, p position) error {
	if p.Seq == 0 {
		return nil
	}
	for {
		if w.shipping.Load() {
			return w.shipThrough(ctx, p)
		}
		var answer shippedAnswer
		err := w.options.Ownership.Ask(ctx, shippedAction, p, &answer)
		switch {
		case err != nil:
			if err := w.awaitState(ctx, p); err != nil {
				return err
			}
			if shipped, err := w.stateCovers(p); err != nil || shipped {
				return err
			}
		case answer.Shipped:
			return nil
		case answer.Error != "":
			return fmt.Errorf("%w: %s", ErrUnreplicated, answer.Error)
		}
	}
}

// awaitState waits a little before the state in Dir is looked at again.
func (w *Writer) awaitState(ctx context.Context, p position) error {
	select {
	case <-ctx.Done():
		return fmt.Errorf("stream %s: %w: %w", p.Stream, ErrUnreplicated, ctx.Err())
	case <-w.life.Done():
		return fmt.Errorf("stream %s: %w: the writer closed", p.Stream, ErrUnreplicated)
	case <-time.After(shippedPoll):
		return nil
	}
}

func (w *Writer) stateCovers(p position) (bool, error) {
	state, err := readWriterState(w.options.Dir)
	return state.Streams[p.Stream].covers(p), err
}

// answerShipped answers another process's replicate.
func (w *Writer) answerShipped(ctx context.Context, request json.RawMessage) (any, error) {
	var p position
	if err := json.Unmarshal(request, &p); err != nil {
		return nil, err
	}
	if !w.shipping.Load() {
		return nil, errors.New("this process does not ship yet")
	}
	err := w.shipThrough(ctx, p)
	if err == nil {
		return shippedAnswer{Shipped: true}, nil
	}
	if ctx.Err() != nil {
		return shippedAnswer{}, nil
	}
	return shippedAnswer{Error: err.Error()}, nil
}

// shipThrough waits for a shipment that covers p, starting one if none is to
// come. It fails with the shipment: the next one tries the same rows again.
func (w *Writer) shipThrough(ctx context.Context, p position) error {
	for attempt := 0; ; attempt++ {
		w.mu.Lock()
		if w.state.Streams[p.Stream].covers(p) {
			w.mu.Unlock()
			return nil
		}
		if w.life.Err() != nil {
			w.mu.Unlock()
			return fmt.Errorf("stream %s: %w: the writer closed", p.Stream, ErrUnreplicated)
		}
		if attempt > 1 {
			w.mu.Unlock()
			return fmt.Errorf("stream %s: row %d was removed before it was shipped: %w", p.Stream, p.Seq, recordstore.ErrNotFound)
		}
		next := w.flights[p.Stream]
		if next == nil {
			next = &flight{done: make(chan struct{})}
			w.flights[p.Stream] = next
			w.running.Go(func() { w.fly(next, p.Stream) })
		}
		w.mu.Unlock()
		select {
		case <-ctx.Done():
			return fmt.Errorf("stream %s: %w: %w", p.Stream, ErrUnreplicated, ctx.Err())
		case <-next.done:
		}
		if next.err != nil {
			return fmt.Errorf("%w: %w", ErrUnreplicated, next.err)
		}
	}
}

// fly ships stream after AckDelay. Appends join the flight until it is its turn.
func (w *Writer) fly(f *flight, stream string) {
	defer close(f.done)
	delay := time.NewTimer(w.options.AckDelay)
	defer delay.Stop()
	select {
	case <-delay.C:
	case <-w.life.Done():
	}
	f.err = w.shipStream(w.life, stream, func() {
		w.mu.Lock()
		delete(w.flights, stream)
		w.mu.Unlock()
	})
}
