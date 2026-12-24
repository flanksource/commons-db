package plugin

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/flanksource/clicky/jsonrpc"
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
	process *jsonrpc.Process
	timeout time.Duration

	mu   sync.Mutex
	info Info
}

func newClient(binary Binary, options Options) *client {
	c := &client{binary: binary, timeout: options.Timeout}
	process, err := jsonrpc.NewProcess(jsonrpc.ProcessOptions{
		Command: []string{binary.Path},
		Env:     jsonrpc.InheritEnv(inherited, append(ownVariables(binary.Type), "XDG_")),
		Idle:    options.Idle,
		Initialize: func(ctx context.Context, call jsonrpc.Call) error {
			return c.initialize(ctx, call, options.Host)
		},
	})
	if err != nil {
		panic(fmt.Sprintf("connection plugin %+v: %v", binary, err)) // only an empty path is refused
	}
	c.process = process
	return c
}

// ownVariables are the prefixes of the variables for typ: ACME_*, and
// ACMECONFIG* and ACMECONTEXT* as KUBECONFIG is spelt. A bare ACME would give
// a plugin named a or git the credentials in AWS_* or GITHUB_*.
func ownVariables(typ string) []string {
	name := strings.ToUpper(strings.ReplaceAll(typ, "-", "_"))
	return []string{name + "_", name + "CONFIG", name + "CONTEXT"}
}

func (c *client) initialize(ctx context.Context, call jsonrpc.Call, host string) error {
	var info Info
	if err := call(ctx, MethodInitialize, InitializeRequest{Protocol: Protocol, Host: host}, &info); err != nil {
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
	if err := c.process.Start(ctx); err != nil {
		return Info{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.info, nil
}

func (c *client) call(ctx context.Context, method string, params, result any) error {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	return fromRPC(c.process.Call(ctx, method, params, result))
}
