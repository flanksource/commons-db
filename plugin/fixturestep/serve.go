package fixturestep

import (
	"context"
	"encoding/json"

	"github.com/flanksource/clicky/jsonrpc"

	"github.com/flanksource/commons-db/plugin"
)

// Kind is a kind of step a program serves.
type Kind interface {
	// Info describes the kind; Serve fills in Protocol.
	Info() Info
	// Execute runs a step once. Several may run at the same time.
	Execute(ctx context.Context, request ExecuteRequest, run Run) (Outcome, error)
}

// Observer is a Kind whose steps can be waited on.
type Observer interface {
	Observe(ctx context.Context, request ObserveRequest) (Observation, error)
}

// Run tells the host how a running step goes.
type Run struct {
	id     string
	notify plugin.Notify
}

// Log gives the host output of the step.
func (r Run) Log(text string) error { return r.notify(NotifyLog, Log{RunID: r.id, Text: text}) }

// Progress tells the host how far the step is.
func (r Run) Progress(progress Progress) error {
	progress.RunID = r.id
	return r.notify(NotifyProgress, progress)
}

// Serve answers a host on this process's stdin and stdout until stdin closes.
// See plugin.Serve for what becomes of os.Stdout.
func Serve(ctx context.Context, kind Kind) error {
	if err := kind.Info().Validate(); err != nil {
		return err
	}
	return plugin.Serve(ctx, func(notify plugin.Notify) jsonrpc.Handler {
		return func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			result, err := handle(ctx, kind, call{method: method, params: params, notify: notify})
			return result, plugin.ToRPC(err)
		}
	})
}

type call struct {
	method string
	params json.RawMessage
	notify plugin.Notify
}

func handle(ctx context.Context, kind Kind, c call) (any, error) {
	observer, observes := kind.(Observer)
	switch {
	case c.method == plugin.MethodInitialize:
		info := kind.Info()
		info.Protocol, info.Observes = Protocol, observes
		return info, nil
	case c.method == MethodExecute:
		return plugin.With(c.params, func(request ExecuteRequest) (any, error) {
			outcome, err := kind.Execute(ctx, request, Run{id: request.RunID, notify: c.notify})
			if notifyErr := c.notify(plugin.NotifyCompleted, request.RunID); notifyErr != nil {
				return nil, notifyErr
			}
			if err != nil {
				return nil, err
			}
			return outcome, outcome.Validate()
		})
	case c.method == MethodObserve && observes:
		return plugin.With(c.params, func(request ObserveRequest) (any, error) {
			observation, err := observer.Observe(ctx, request)
			if notifyErr := c.notify(plugin.NotifyCompleted, request.RunID); notifyErr != nil {
				return nil, notifyErr
			}
			return observation, err
		})
	}
	return nil, jsonrpc.MethodNotFound(c.method)
}
