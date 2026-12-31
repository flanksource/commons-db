package eventsource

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

// stopGrace is how long a plugin has to end a subscription its host cancelled.
const stopGrace = 10 * time.Second

type Options struct {
	// Binaries are the plugins to use, normally what Family's Discover finds.
	Binaries []plugin.Binary
	// Host names this program to its plugins.
	Host string
	// Idle is how long an unused plugin keeps running; 0 is five minutes. One
	// with a subscription is in use.
	Idle time.Duration
	// Timeout bounds each request but a subscription; 0 is one minute.
	Timeout time.Duration
	// Start is how long a plugin has to say what it is; 0 is one minute.
	Start time.Duration
}

// Emit takes one event, returning once it is stored.
type Emit func(ctx context.Context, event Event) error

// Registry is the kinds a host's plugins add. It starts a plugin when it is
// first asked something, and is safe for concurrent use. A nil Registry has none.
type Registry struct {
	binaries []plugin.Binary
	clients  map[string]*client
}

type client struct {
	*plugin.Client

	mu            sync.Mutex
	info          Info
	subscriptions map[string]*subscription
}

// subscription hands events from the plugin's reader to its own goroutine, so
// storing one never holds up what else the plugin says.
type subscription struct {
	events chan Event
	early  chan struct{}
	once   sync.Once
}

func Open(options Options) *Registry {
	registry := &Registry{binaries: slices.Clone(options.Binaries), clients: map[string]*client{}}
	for _, binary := range options.Binaries {
		if binary.Problem != "" {
			continue
		}
		c := &client{subscriptions: map[string]*subscription{}}
		c.Client = plugin.NewClient(plugin.ClientOptions{
			Binary: binary, Protocol: Protocol, Host: options.Host, Idle: options.Idle,
			Timeout: options.Timeout, Start: options.Start, Grace: stopGrace, Accept: c.accept, OnNotification: c.notified,
		})
		registry.clients[binary.Type] = c
	}
	return registry
}

func (c *client) accept(answer json.RawMessage) error {
	var info Info
	if err := json.Unmarshal(answer, &info); err != nil {
		return fmt.Errorf("its answer to %s is not an event source: %w", plugin.MethodInitialize, err)
	}
	if kind := c.Binary().Type; info.Kind != kind {
		return fmt.Errorf("its name says it adds event source %q, and it says %q", kind, info.Kind)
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
	if method != NotifyReceived {
		logger.Debugf("%s notified of %s, which this host does not know", c.Binary().Path, method)
		return
	}
	var received Received
	if err := json.Unmarshal(params, &received); err != nil {
		logger.Warnf("%s sent a %s that does not decode: %v", c.Binary().Path, method, err)
		return
	}
	c.mu.Lock()
	sub := c.subscriptions[received.RunID]
	c.mu.Unlock()
	if sub == nil {
		return // it was cancelled
	}
	select {
	case sub.events <- received.Event:
	default:
		sub.once.Do(func() { close(sub.early) })
	}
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
	return nil, fmt.Errorf("there is no event source %q: no %s%s executable is in %s or $PATH", kind, prefix, kind, DirVariable)
}

// Info is what the plugin for kind says of it.
func (r *Registry) Info(ctx context.Context, kind string) (Info, error) {
	c, err := r.client(kind)
	if err != nil {
		return Info{}, err
	}
	if err := c.Start(ctx); err != nil {
		return Info{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.info, nil
}

// Subscribe gives emit each event of a source of kind, one at a time, until ctx
// ends, emit fails or the plugin does. It always returns an error: ctx's when
// the caller ended it.
func (r *Registry) Subscribe(ctx context.Context, kind string, request SubscribeRequest, emit Emit) error {
	c, err := r.client(kind)
	if err != nil {
		return err
	}
	request.RunID = rand.Text()
	sub := &subscription{events: make(chan Event, 1), early: make(chan struct{})}
	c.mu.Lock()
	c.subscriptions[request.RunID] = sub
	c.mu.Unlock()

	call, cancel := context.WithCancel(ctx)
	ended := make(chan error, 1)
	go func() { ended <- c.Call(call, MethodSubscribe, request, nil) }()
	stop := func(cause error) error {
		cancel()
		logger.Debugf("%s: subscription to %s stopped: %v", c.Binary().Path, request.Source, <-ended)
		return cause
	}
	defer cancel()
	defer func() {
		c.mu.Lock()
		delete(c.subscriptions, request.RunID)
		c.mu.Unlock()
	}()
	for {
		select {
		case err := <-ended:
			if err == nil {
				err = fmt.Errorf("%s ended its subscription to %s", c.Binary().Path, request.Source)
			}
			return err
		case <-sub.early:
			return stop(fmt.Errorf("%s sent %s an event before its last one was acknowledged", c.Binary().Path, request.Source))
		case event := <-sub.events:
			if err := event.Validate(); err != nil {
				return stop(fmt.Errorf("%s: %s: %w", c.Binary().Path, request.Source, err))
			}
			if err := emit(call, event); err != nil {
				return stop(err)
			}
			if err := c.Call(call, MethodAck, AckRequest{RunID: request.RunID, ID: event.ID}, nil); err != nil {
				return stop(fmt.Errorf("acknowledge event %q of %s: %w", event.ID, request.Source, err))
			}
		}
	}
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
