package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/flanksource/clicky/jsonrpc"
	"github.com/flanksource/commons/logger"
)

// inherited are the variables every plugin sees besides its own (ownVariables):
// enough to find its config, a kubeconfig and an AWS profile, and none that
// holds a credential.
var inherited = []string{
	"PATH", "HOME", "USER", "TMPDIR", "KUBECONFIG", "KUBERNETES_SERVICE_HOST", "KUBERNETES_SERVICE_PORT",
	"AWS_PROFILE", "AWS_REGION", "AWS_DEFAULT_REGION", "AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE",
}

// client is one plugin.
type client struct {
	binary  Binary
	host    string
	idle    time.Duration
	timeout time.Duration

	mu      sync.Mutex
	process *jsonrpc.Process
	closed  bool
	info    Info
}

func newClient(binary Binary, options Options) *client {
	c := &client{binary: binary, host: options.Host, idle: options.Idle, timeout: options.Timeout}
	c.process = c.newProcess()
	return c
}

func (c *client) newProcess() *jsonrpc.Process {
	process, err := jsonrpc.NewProcess(jsonrpc.ProcessOptions{
		Command:    []string{c.binary.Path},
		Env:        jsonrpc.InheritEnv(inherited, append(ownVariables(c.binary.Type), "XDG_")),
		Idle:       c.idle,
		Initialize: c.initialize,
	})
	if err != nil {
		panic(fmt.Sprintf("connection plugin %+v: %v", c.binary, err)) // only an empty path is refused
	}
	return process
}

// ownVariables are the prefixes of the variables for typ: ACME_*, and
// ACMECONFIG* and ACMECONTEXT* as KUBECONFIG is spelt. A bare ACME would give
// a plugin named a or git the credentials in AWS_* or GITHUB_*.
func ownVariables(typ string) []string {
	name := strings.ToUpper(strings.ReplaceAll(typ, "-", "_"))
	return []string{name + "_", name + "CONFIG", name + "CONTEXT"}
}

func (c *client) initialize(ctx context.Context, call jsonrpc.Call) error {
	var info Info
	if err := call(ctx, MethodInitialize, InitializeRequest{Protocol: Protocol, Host: c.host}, &info); err != nil {
		return fromRPC(err)
	}
	if major(info.Protocol) != major(Protocol) {
		return fmt.Errorf("it speaks %q and this program speaks %q: update the older of the two", info.Protocol, Protocol)
	}
	if info.Type != c.binary.Type {
		return fmt.Errorf("its name says it adds connection type %q, and it says %q", c.binary.Type, info.Type)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.info = info
	return nil
}

// major is protocol without its minor version: flanksource.connections/v1 of
// flanksource.connections/v1.2.
func major(protocol string) string {
	name, version, _ := strings.Cut(protocol, "/")
	version, _, _ = strings.Cut(version, ".")
	return name + "/" + version
}

func (c *client) describe(ctx context.Context) (Info, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	if err := c.run(ctx, func(process *jsonrpc.Process) error { return process.Start(ctx) }); err != nil {
		return Info{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.info, nil
}

func (c *client) call(ctx context.Context, method string, params, result any) error {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	// answer is the call's own, which may outlive this one: see run.
	var answer json.RawMessage
	if err := c.run(ctx, func(process *jsonrpc.Process) error { return process.Call(ctx, method, params, &answer) }); err != nil {
		return fromRPC(err)
	}
	if result == nil {
		return nil
	}
	if err := json.Unmarshal(answer, result); err != nil {
		// Neither the answer nor err, which may quote it, is shown: it may hold a credential.
		return fmt.Errorf("%s: its answer to %s, %d bytes, does not decode as %T", c.binary.Path, method, len(answer), result)
	}
	return nil
}

// run is do with the plugin's process, returning when ctx ends even if do does
// not: a write to a plugin that has stopped reading ends only with its process.
// One still stuck a timeout later has its process replaced.
func (c *client) run(ctx context.Context, do func(*jsonrpc.Process) error) error {
	c.mu.Lock()
	process := c.process
	c.mu.Unlock()
	done := make(chan error, 1)
	go func() { done <- do(process) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	go func() {
		select {
		case err := <-done:
			logger.Debugf("%s ended a call its caller had given up on: %v", c.binary.Path, err)
		case <-time.After(c.timeout):
			c.replace(process)
		}
	}()
	return fmt.Errorf("%s: %w", c.binary.Path, ctx.Err())
}

func (c *client) replace(stuck *jsonrpc.Process) {
	c.mu.Lock()
	if c.process == stuck && !c.closed {
		c.process = c.newProcess()
	}
	c.mu.Unlock()
	if err := stuck.Close(); err != nil {
		logger.Debugf("stop %s, which had stopped reading: %v", c.binary.Path, err)
	}
}

func (c *client) close() error {
	c.mu.Lock()
	c.closed = true
	process := c.process
	c.mu.Unlock()
	return process.Close()
}
