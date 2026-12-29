package fixturestep

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/flanksource/commons/logger"

	"github.com/flanksource/commons-db/plugin"
)

const (
	// maxStep bounds a step whose fixture sets no timeout.
	maxStep = 24 * time.Hour
	// stopGrace is how long a plugin has to give up a step its host cancelled.
	stopGrace = 30 * time.Second
	// startTimeout bounds asking a plugin what it is.
	startTimeout = time.Minute
)

type Options struct {
	// Binaries are the plugins to use, normally what Family's Discover finds.
	Binaries []plugin.Binary
	// Host names this program to its plugins.
	Host string
	// Idle is how long an unused plugin keeps running; 0 is five minutes.
	Idle time.Duration
}

// Events is given what a running step says; a nil func ignores it.
type Events struct {
	Log      func(Log)
	Progress func(Progress)
}

// Registry is the kinds a host's plugins add. It starts a plugin when it is
// first asked something, and is safe for concurrent use. A nil Registry has none.
type Registry struct {
	binaries []plugin.Binary
	clients  map[string]*client
}

type client struct {
	*plugin.Client

	mu     sync.Mutex
	info   Info
	events map[string]Events
}

func Open(options Options) *Registry {
	registry := &Registry{binaries: slices.Clone(options.Binaries), clients: map[string]*client{}}
	for _, binary := range options.Binaries {
		if binary.Problem != "" {
			continue
		}
		c := &client{events: map[string]Events{}}
		c.Client = plugin.NewClient(plugin.ClientOptions{
			Binary: binary, Protocol: Protocol, Host: options.Host, Idle: options.Idle,
			Timeout: maxStep, Grace: stopGrace, Accept: c.accept, OnNotification: c.notified,
		})
		registry.clients[binary.Type] = c
	}
	return registry
}

func (c *client) accept(answer json.RawMessage) error {
	var info Info
	if err := json.Unmarshal(answer, &info); err != nil {
		return fmt.Errorf("its answer to %s is not a fixture step: %w", plugin.MethodInitialize, err)
	}
	if kind := c.Binary().Type; info.Kind != kind {
		return fmt.Errorf("its name says it adds fixture step %q, and it says %q", kind, info.Kind)
	}
	if err := info.Validate(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.info = info
	return nil
}

func (c *client) notified(method string, params json.RawMessage) {
	var err error
	switch method {
	case NotifyLog:
		var log Log
		if err = json.Unmarshal(params, &log); err == nil {
			if give := c.eventsOf(log.RunID).Log; give != nil {
				give(log)
			}
		}
	case NotifyProgress:
		var progress Progress
		if err = json.Unmarshal(params, &progress); err == nil {
			if give := c.eventsOf(progress.RunID).Progress; give != nil {
				give(progress)
			}
		}
	default:
		logger.Debugf("%s notified of %s, which this host does not know", c.Binary().Path, method)
	}
	if err != nil {
		logger.Warnf("%s sent a %s that does not decode: %v", c.Binary().Path, method, err)
	}
}

func (c *client) eventsOf(runID string) Events {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.events[runID]
}

// Binaries are the plugins found, including those with a Problem.
func (r *Registry) Binaries() []plugin.Binary {
	if r == nil {
		return nil
	}
	return slices.Clone(r.binaries)
}

// Kinds are the kinds the plugins add.
func (r *Registry) Kinds() []string {
	if r == nil {
		return nil
	}
	return slices.Sorted(maps.Keys(r.clients))
}

func (r *Registry) client(kind string) (*client, error) {
	if r != nil {
		if c, ok := r.clients[kind]; ok {
			return c, nil
		}
	}
	return nil, fmt.Errorf("there is no fixture step %q: no %s%s executable is in %s or $PATH", kind, prefix, kind, DirVariable)
}

// Info is what the plugin for kind says of it.
func (r *Registry) Info(ctx context.Context, kind string) (Info, error) {
	c, err := r.client(kind)
	if err != nil {
		return Info{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	if err := c.Start(ctx); err != nil {
		return Info{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.info, nil
}

// Execute runs a step of kind, giving events what it says meanwhile.
func (r *Registry) Execute(ctx context.Context, kind string, request ExecuteRequest, events Events) (Outcome, error) {
	c, err := r.client(kind)
	if err != nil {
		return Outcome{}, err
	}
	request.RunID = rand.Text()
	c.mu.Lock()
	c.events[request.RunID] = events
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.events, request.RunID)
	}()
	var outcome Outcome
	if err := c.Call(ctx, MethodExecute, request, &outcome); err != nil {
		return Outcome{}, err
	}
	if err := outcome.Validate(); err != nil {
		return Outcome{}, fmt.Errorf("%s: %w", c.Binary().Path, err)
	}
	return outcome, nil
}

// Observe reads the state a step of kind waits on, from its outcome's Handle.
func (r *Registry) Observe(ctx context.Context, kind string, handle json.RawMessage) (Observation, error) {
	c, err := r.client(kind)
	if err != nil {
		return Observation{}, err
	}
	var observation Observation
	err = c.Call(ctx, MethodObserve, ObserveRequest{RunID: rand.Text(), Handle: handle}, &observation)
	return observation, err
}

// Close stops the plugins.
func (r *Registry) Close() error {
	if r == nil {
		return nil
	}
	var problems []error
	for _, c := range r.clients {
		problems = append(problems, c.Close())
	}
	return errors.Join(problems...)
}
