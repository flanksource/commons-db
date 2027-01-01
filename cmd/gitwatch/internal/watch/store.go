package watch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/flanksource/commons-db/git/githubevents"
	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/githublog"
	"github.com/flanksource/commons-db/recordstore/sqlite"
)

const (
	batchSize = 500
	// idle is how often a tail looks at the log without being woken, which keeps
	// the projector's streams Live.
	idle = 20 * time.Second
)

// store is the event log of this computer: the Log webhooks are appended to and
// the Feed the projector reads.
type store struct {
	backend *sqlite.Backend

	mu sync.Mutex
	// appended is closed, and replaced, when events are appended.
	appended chan struct{}
}

func openStore(path string) (*store, error) {
	schemas := recordstore.NewSchemas()
	if err := githublog.Register(schemas); err != nil {
		return nil, err
	}
	backend, err := sqlite.Open(sqlite.Options{Path: path, Schema: schemas.Kind, TTL: githublog.Expire, SweepInterval: time.Hour})
	if err != nil {
		return nil, err
	}
	return &store{backend: backend, appended: make(chan struct{})}, nil
}

func (s *store) Append(ctx context.Context, stream string, events []githubevents.Event) error {
	if err := (githublog.Log{Backend: s.backend}).Append(ctx, stream, events); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	close(s.appended)
	s.appended = make(chan struct{})
	return nil
}

func (s *store) next() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.appended
}

func (s *store) Streams(ctx context.Context) ([]string, error) {
	metas, err := s.backend.Streams(ctx)
	if err != nil {
		return nil, err
	}
	streams := make([]string, len(metas))
	for i, meta := range metas {
		streams[i] = meta.Stream
	}
	return streams, nil
}

// Snapshot is the empty state: the whole log is read at every start.
func (s *store) Snapshot(context.Context, string) (*githubevents.State, string, error) {
	return githubevents.NewState(), "0", nil
}

func (s *store) Tail(ctx context.Context, stream, cursor string, fn func(githubevents.Batch) error) error {
	after, err := strconv.ParseInt(cursor, 10, 64)
	if err != nil {
		return fmt.Errorf("cursor %q of %s is not a sequence: %w", cursor, stream, err)
	}
	for {
		appended := s.next()
		if after, err = s.read(ctx, stream, after, fn); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-appended:
		case <-time.After(idle):
		}
	}
}

// read hands fn everything after after, and returns where it got to.
func (s *store) read(ctx context.Context, stream string, after int64, fn func(githubevents.Batch) error) (int64, error) {
	var events []githubevents.Event
	err := s.backend.Scan(ctx, stream, after, func(seq int64, row recordstore.Row) error {
		event, err := decode(row)
		if err != nil {
			return fmt.Errorf("event %d of %s: %w", seq, stream, err)
		}
		after = seq
		if events = append(events, event); len(events) < batchSize {
			return nil
		}
		batch := githubevents.Batch{Events: events}
		events = nil
		return fn(batch)
	})
	if errors.Is(err, recordstore.ErrNotFound) {
		// It expired; a stream that starts again counts from the beginning.
		after, err = 0, nil
	}
	if err != nil {
		return after, err
	}
	return after, fn(githubevents.Batch{Events: events, Current: true})
}

func decode(row recordstore.Row) (githubevents.Event, error) {
	var event githubevents.Event
	data, err := json.Marshal(row)
	if err != nil {
		return event, err
	}
	return event, json.Unmarshal(data, &event)
}
