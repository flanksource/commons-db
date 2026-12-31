package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/flanksource/clicky/jsonrpc"
	"github.com/flanksource/commons/logger"
)

const (
	defaultIdle    = 5 * time.Minute
	defaultTimeout = time.Minute
	defaultStart   = time.Minute
)

// inherited are the variables every plugin sees besides its own (ownVariables):
// enough to find its config, a kubeconfig, an AWS profile and the plugins it
// uses itself, and none that holds a credential.
var inherited = []string{
	"PATH", "HOME", "USER", "TMPDIR", "KUBECONFIG", "KUBERNETES_SERVICE_HOST", "KUBERNETES_SERVICE_PORT",
	"AWS_PROFILE", "AWS_REGION", "AWS_DEFAULT_REGION", "AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE",
	"CONNECTION_PLUGINS_DIR", "DATASOURCE_PLUGINS_DIR", "FIXTURE_PLUGINS_DIR", "EVENT_PLUGINS_DIR",
}

// MethodInitialize is every protocol's handshake: InitializeRequest → an
// answer with at least a protocol.
const MethodInitialize = "initialize"

// NotifyCompleted acknowledges the end of a request identified by CompletionID.
// The RPC client stops listening for the ordinary reply on local cancellation.
const NotifyCompleted = "request/completed"

type InitializeRequest struct {
	Protocol string `json:"protocol"`
	// Host names the program asking, such as gavel.
	Host string `json:"host,omitempty"`
}

type ClientOptions struct {
	Binary Binary
	// Protocol is the version the host speaks. A plugin that speaks another
	// major version is refused.
	Protocol string
	// Host names this program to the plugin.
	Host string
	// Idle is how long an unused plugin keeps running; 0 is five minutes.
	Idle time.Duration
	// Timeout bounds each request; 0 is one minute. One whose params have an
	// Unbounded method answering true ends only with its caller's context.
	Timeout time.Duration
	// Start bounds the handshake, also when a call starts the plugin; 0 is one
	// minute.
	Start time.Duration
	// Grace is how long a call may run on after its caller gives up, before the
	// plugin is taken for stuck and replaced; 0 is Timeout.
	Grace time.Duration
	// Accept reads the plugin's answer to the handshake each time it starts. Its
	// error stops the plugin.
	Accept func(answer json.RawMessage) error
	// OnNotification is what the plugin says between answers; nil ignores it.
	OnNotification func(method string, params json.RawMessage)
}

// Client is one plugin. It starts the program when first asked something, and
// is safe for concurrent use.
type Client struct {
	options ClientOptions

	mu          sync.Mutex
	process     *jsonrpc.Process
	closed      bool
	completions sync.Map
}

func NewClient(options ClientOptions) *Client {
	if options.Idle == 0 {
		options.Idle = defaultIdle
	}
	if options.Timeout == 0 {
		options.Timeout = defaultTimeout
	}
	if options.Start == 0 {
		options.Start = defaultStart
	}
	if options.Grace == 0 {
		options.Grace = options.Timeout
	}
	c := &Client{options: options}
	c.process = c.newProcess()
	return c
}

func (c *Client) Binary() Binary { return c.options.Binary }

func (c *Client) newProcess() *jsonrpc.Process {
	process, err := jsonrpc.NewProcess(jsonrpc.ProcessOptions{
		Command:    []string{c.options.Binary.Path},
		Env:        jsonrpc.InheritEnv(inherited, append(ownVariables(c.options.Binary.Type), "XDG_")),
		Idle:       c.options.Idle,
		Initialize: c.initialize,
		Handlers:   jsonrpc.Handlers{OnNotification: c.notified},
	})
	if err != nil {
		panic(fmt.Sprintf("plugin %+v: %v", c.options.Binary, err)) // only an empty path is refused
	}
	return process
}

func (c *Client) notified(method string, params json.RawMessage) {
	if method != NotifyCompleted {
		if c.options.OnNotification != nil {
			c.options.OnNotification(method, params)
		}
		return
	}
	var id string
	if err := json.Unmarshal(params, &id); err != nil {
		logger.Warnf("%s sent an invalid completion: %v", c.options.Binary.Path, err)
		return
	}
	if done, ok := c.completions.LoadAndDelete(id); ok {
		close(done.(chan struct{}))
	}
}

// ownVariables are the prefixes of the variables for typ: ACME_*, and
// ACMECONFIG* and ACMECONTEXT* as KUBECONFIG is spelt. A bare ACME would give
// a plugin named a or git the credentials in AWS_* or GITHUB_*.
func ownVariables(typ string) []string {
	name := strings.ToUpper(strings.ReplaceAll(typ, "-", "_"))
	return []string{name + "_", name + "CONFIG", name + "CONTEXT"}
}

func (c *Client) initialize(ctx context.Context, call jsonrpc.Call) error {
	ctx, cancel := context.WithTimeout(ctx, c.options.Start)
	defer cancel()
	var answer json.RawMessage
	if err := call(ctx, MethodInitialize, InitializeRequest{Protocol: c.options.Protocol, Host: c.options.Host}, &answer); err != nil {
		return FromRPC(err)
	}
	var spoken struct {
		Protocol string `json:"protocol"`
	}
	if err := json.Unmarshal(answer, &spoken); err != nil {
		return fmt.Errorf("its answer to %s is not an object with a protocol: %w", MethodInitialize, err)
	}
	if major(spoken.Protocol) != major(c.options.Protocol) {
		return fmt.Errorf("it speaks %q and this program speaks %q: update the older of the two", spoken.Protocol, c.options.Protocol)
	}
	if c.options.Accept == nil {
		return nil
	}
	return c.options.Accept(answer)
}

// major is protocol without its minor version: flanksource.connections/v1 of
// flanksource.connections/v1.2.
func major(protocol string) string {
	name, version, _ := strings.Cut(protocol, "/")
	version, _, _ = strings.Cut(version, ".")
	return name + "/" + version
}

// Start runs the plugin and its handshake, when it is not running already.
func (c *Client) Start(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, c.options.Timeout)
	defer cancel()
	return c.run(ctx, "", func(process *jsonrpc.Process) error { return process.Start(ctx) })
}

// Call asks the plugin and decodes its answer into result, which may be nil.
func (c *Client) Call(ctx context.Context, method string, params, result any) error {
	if request, ok := params.(interface{ Unbounded() bool }); !ok || !request.Unbounded() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.options.Timeout)
		defer cancel()
	}
	// answer is the call's own, which may outlive this one: see run.
	var answer json.RawMessage
	var id string
	if request, ok := params.(interface{ CompletionID() string }); ok {
		id = request.CompletionID()
	}
	if err := c.run(ctx, id, func(process *jsonrpc.Process) error { return process.Call(ctx, method, params, &answer) }); err != nil {
		return FromRPC(err)
	}
	if result == nil {
		return nil
	}
	if err := json.Unmarshal(answer, result); err != nil {
		// Neither the answer nor err, which may quote it, is shown: it may hold a credential.
		return fmt.Errorf("%s: its answer to %s, %d bytes, does not decode as %T", c.options.Binary.Path, method, len(answer), result)
	}
	return nil
}

// run is do with the plugin's process, returning when ctx ends even if do does
// not: a write to a plugin that has stopped reading ends only with its process.
// One still stuck a grace later has its process replaced.
func (c *Client) run(ctx context.Context, id string, do func(*jsonrpc.Process) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var completed chan struct{}
	if id != "" {
		completed = make(chan struct{})
		if _, loaded := c.completions.LoadOrStore(id, completed); loaded {
			return fmt.Errorf("duplicate plugin request %q", id)
		}
	}
	c.mu.Lock()
	process := c.process
	c.mu.Unlock()
	done := make(chan error, 1)
	go func() {
		err := do(process)
		// Only requests with a completion ID can acknowledge remote cancellation.
		if completed == nil || ctx.Err() == nil || !errors.Is(err, ctx.Err()) {
			done <- err
		}
	}()
	select {
	case err := <-done:
		c.completions.CompareAndDelete(id, completed)
		return err
	case <-ctx.Done():
	}
	go func() {
		defer c.completions.CompareAndDelete(id, completed)
		select {
		case <-completed:
		case <-done:
		case <-time.After(c.options.Grace):
			c.replace(process)
		}
	}()
	return fmt.Errorf("%s: %w", c.options.Binary.Path, ctx.Err())
}

func (c *Client) replace(stuck *jsonrpc.Process) {
	c.mu.Lock()
	if c.process == stuck && !c.closed {
		c.process = c.newProcess()
	}
	c.mu.Unlock()
	if err := stuck.Close(); err != nil {
		logger.Debugf("stop %s, which had stopped reading: %v", c.options.Binary.Path, err)
	}
}

// Close stops the plugin for good.
func (c *Client) Close() error {
	c.mu.Lock()
	c.closed = true
	process := c.process
	c.mu.Unlock()
	return process.Close()
}
