package datasource

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/flanksource/commons-db/plugin"
)

// defaultTimeout bounds one page. A source may read everything it has before it
// answers the first.
const defaultTimeout = 10 * time.Minute

type Options struct {
	// Binaries are the plugins to use, normally what Family's Discover finds.
	Binaries []plugin.Binary
	// Host names this program to its plugins.
	Host string
	// Idle is how long an unused plugin keeps running; 0 is five minutes.
	Idle time.Duration
	// Timeout bounds each page; 0 is ten minutes.
	Timeout time.Duration
}

// Registry is the data sources a host's plugins add. It starts a plugin when it
// is first asked something, and is safe for concurrent use. A nil Registry has
// none.
type Registry struct {
	binaries []plugin.Binary
	clients  map[string]*client
}

type client struct {
	*plugin.Client

	mu   sync.Mutex
	info Info
}

func Open(options Options) *Registry {
	if options.Timeout == 0 {
		options.Timeout = defaultTimeout
	}
	registry := &Registry{binaries: slices.Clone(options.Binaries), clients: map[string]*client{}}
	for _, binary := range options.Binaries {
		if binary.Problem != "" {
			continue
		}
		c := &client{}
		c.Client = plugin.NewClient(plugin.ClientOptions{
			Binary: binary, Protocol: Protocol, Host: options.Host, Idle: options.Idle, Timeout: options.Timeout, Accept: c.accept,
		})
		registry.clients[binary.Type] = c
	}
	return registry
}

func (c *client) accept(answer json.RawMessage) error {
	var info Info
	if err := json.Unmarshal(answer, &info); err != nil {
		return fmt.Errorf("its answer to %s is not a data source: %w", plugin.MethodInitialize, err)
	}
	if typ := c.Binary().Type; info.Type != typ {
		return fmt.Errorf("its name says it adds data source %q, and it says %q", typ, info.Type)
	}
	if err := info.Validate(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.info = info
	return nil
}

// Binaries are the plugins found, including those with a Problem.
func (r *Registry) Binaries() []plugin.Binary {
	if r == nil {
		return nil
	}
	return slices.Clone(r.binaries)
}

// Types are the data sources the plugins add.
func (r *Registry) Types() []string {
	if r == nil {
		return nil
	}
	return slices.Sorted(maps.Keys(r.clients))
}

func (r *Registry) client(typ string) (*client, error) {
	if r != nil {
		if c, ok := r.clients[typ]; ok {
			return c, nil
		}
	}
	return nil, fmt.Errorf("there is no data source %q: no %s%s executable is in %s or $PATH", typ, prefix, typ, DirVariable)
}

// Info is what the plugin for typ says of it.
func (r *Registry) Info(ctx context.Context, typ string) (Info, error) {
	c, err := r.client(typ)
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

// Read is one page of a table of typ.
func (r *Registry) Read(ctx context.Context, typ string, request ReadRequest) (ReadResponse, error) {
	info, err := r.Info(ctx, typ)
	if err != nil {
		return ReadResponse{}, err
	}
	if err := info.allows(request); err != nil {
		return ReadResponse{}, err
	}
	var page ReadResponse
	if err := r.clients[typ].Call(ctx, MethodRead, request, &page); err != nil {
		return ReadResponse{}, err
	}
	if len(page.Rows) > request.Limit {
		return ReadResponse{}, fmt.Errorf("%s answered %d %s rows when asked for at most %d", r.clients[typ].Binary().Path, len(page.Rows), request.Table, request.Limit)
	}
	return page, nil
}

// Pages is every page of a table of typ, from the first. It yields at most one
// error, and then stops.
func (r *Registry) Pages(ctx context.Context, typ string, request ReadRequest) iter.Seq2[ReadResponse, error] {
	return func(yield func(ReadResponse, error) bool) {
		for {
			page, err := r.Read(ctx, typ, request)
			if err == nil && page.Next != "" && page.Next == request.Cursor {
				err = fmt.Errorf("%s answered the same cursor twice reading %s", r.clients[typ].Binary().Path, request.Table)
			}
			if err != nil {
				yield(ReadResponse{}, err)
				return
			}
			if !yield(page, nil) || page.Next == "" {
				return
			}
			request.Cursor = page.Next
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
