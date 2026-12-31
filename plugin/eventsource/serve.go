package eventsource

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/flanksource/clicky/jsonrpc"

	"github.com/flanksource/commons-db/plugin"
)

// Source is a kind of event source a program serves.
type Source interface {
	// Info describes the kind; Serve fills in Protocol.
	Info() Info
	// Subscribe emits events until ctx ends. Emit returns once the host has
	// stored the event, so what it came from can be told to forget it. Several
	// subscriptions may run at the same time; each emits one event at a time.
	Subscribe(ctx context.Context, request SubscribeRequest, emit Emit) error
}

// Serve answers a host on this process's stdin and stdout until stdin closes.
// See plugin.Serve for what becomes of os.Stdout.
func Serve(ctx context.Context, source Source) error {
	if err := source.Info().Validate(); err != nil {
		return err
	}
	return plugin.Serve(ctx, func(notify plugin.Notify) jsonrpc.Handler {
		s := &server{source: source, notify: notify, waiting: map[AckRequest]chan struct{}{}}
		return func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			result, err := s.handle(ctx, method, params)
			return result, plugin.ToRPC(err)
		}
	})
}

type server struct {
	source Source
	notify plugin.Notify

	mu sync.Mutex
	// waiting are the events sent and not yet acknowledged.
	waiting map[AckRequest]chan struct{}
}

func (s *server) handle(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case plugin.MethodInitialize:
		info := s.source.Info()
		info.Protocol = Protocol
		return info, nil
	case MethodSubscribe:
		return plugin.With(params, func(request SubscribeRequest) (any, error) {
			err := s.source.Subscribe(ctx, request, func(ctx context.Context, event Event) error {
				return s.emit(ctx, request.RunID, event)
			})
			if notifyErr := s.notify(plugin.NotifyCompleted, request.RunID); notifyErr != nil {
				return nil, notifyErr
			}
			return struct{}{}, err
		})
	case MethodAck:
		return plugin.With(params, func(request AckRequest) (any, error) { return struct{}{}, s.acknowledge(request) })
	}
	return nil, jsonrpc.MethodNotFound(method)
}

func (s *server) emit(ctx context.Context, runID string, event Event) error {
	key, stored := AckRequest{RunID: runID, ID: event.ID}, make(chan struct{})
	s.mu.Lock()
	s.waiting[key] = stored
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.waiting, key)
		s.mu.Unlock()
	}()
	if err := s.notify(NotifyReceived, Received{RunID: runID, Event: event}); err != nil {
		return err
	}
	select {
	case <-stored:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *server) acknowledge(request AckRequest) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	stored, ok := s.waiting[request]
	if !ok {
		return jsonrpc.InvalidParams(fmt.Errorf("event %q is not waiting to be acknowledged", request.ID))
	}
	delete(s.waiting, request)
	close(stored)
	return nil
}
