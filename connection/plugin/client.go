package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/flanksource/commons-db/plugin"
)

// client is one plugin, and what it last said of its type.
type client struct {
	*plugin.Client

	mu   sync.Mutex
	info Info
}

func newClient(binary Binary, options Options) *client {
	c := &client{}
	c.Client = plugin.NewClient(plugin.ClientOptions{
		Binary: binary, Protocol: Protocol, Host: options.Host, Idle: options.Idle, Timeout: options.Timeout, Accept: c.accept,
	})
	return c
}

func (c *client) accept(answer json.RawMessage) error {
	var info Info
	if err := json.Unmarshal(answer, &info); err != nil {
		return fmt.Errorf("its answer to %s is not a connection type: %w", MethodInitialize, err)
	}
	if typ := c.Binary().Type; info.Type != typ {
		return fmt.Errorf("its name says it adds connection type %q, and it says %q", typ, info.Type)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.info = info
	return nil
}

func (c *client) describe(ctx context.Context) (Info, error) {
	if err := c.Start(ctx); err != nil {
		return Info{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.info, nil
}
