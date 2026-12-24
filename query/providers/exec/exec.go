// Package exec registers the "exec" query provider, which runs a command and
// reads its JSON stdout as rows.
//
// The provider executes whatever command a profile names, so it is opt-in: it
// is registered with every host through query/providers, but refuses to run
// until the host sets EnabledProperty (-P query.exec.enabled=true), or calls
// Enable because it trusts every profile it runs. A server that accepts inline
// profiles opts in only when it trusts every caller that can post one.
package exec

import (
	gocontext "context"
	"fmt"
	"io"
	"os"
	osexec "os/exec"
	"slices"
	"strings"
	"time"

	"github.com/flanksource/commons/properties"

	"github.com/flanksource/commons-db/connection"
	"github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/providers/internal/providerkit"
	"github.com/flanksource/commons-db/shell"
	"github.com/flanksource/commons-db/types"
)

const (
	formatAuto   = "auto"
	formatJSON   = "json"
	formatNDJSON = "ndjson"

	maxReportedStderr = 2048

	// shellRedactionMarker is what shell.RunCmd writes over any env value found
	// in the output; it cannot be switched off for stdout, so it is detected.
	shellRedactionMarker = "[REDACTED]"
)

// EnabledProperty opts a host in to running exec profiles; it defaults to off.
const EnabledProperty = "query.exec.enabled"

func init() {
	query.RegisterProvider(&execProvider{})
}

// Enable opts this host in, for hosts that trust every profile they run (CLI
// and fixture runners). An explicit EnabledProperty, such as -P
// query.exec.enabled=false, still wins.
func Enable() {
	if properties.Get(EnabledProperty) == "" {
		properties.Set(EnabledProperty, "true")
	}
}

func enabled() error {
	if properties.On(false, EnabledProperty) {
		return nil
	}
	return fmt.Errorf("the exec query provider runs commands and is disabled on this host: set -P %s=true to opt in", EnabledProperty)
}

// execProvider runs a command without a shell and turns its JSON stdout into rows.
type execProvider struct{}

func (execProvider) Type() string { return "exec" }

// ExecOptions are decoded from ProviderRequest.Options.
type ExecOptions struct {
	// Command is the executable, resolved on PATH. It is never run through a
	// shell, so templated arguments cannot inject commands.
	Command string `json:"command"`

	// Args are the command's arguments, passed as argv.
	Args []string `json:"args,omitempty"`

	// Env are variables set for the command.
	Env []types.EnvVar `json:"env,omitempty"`

	// PassthroughEnv names host variables handed to the command; the rest of
	// the host environment is withheld.
	PassthroughEnv []string `json:"passthroughEnv,omitempty"`

	// Dir is the working directory; empty runs in a fresh temporary directory.
	Dir string `json:"dir,omitempty"`

	// Format is how stdout is read: json (exactly one value), ndjson (one
	// object per line) or auto (one or more values, the default).
	Format string `json:"format,omitempty"`

	// JSONPath extracts an inner array/object from each value, e.g. "$.items".
	JSONPath string `json:"jsonpath,omitempty"`

	// Timeout is a Go duration after which the command is killed; empty waits
	// for the command or the request's own deadline.
	Timeout string `json:"timeout,omitempty"`

	// ConnectionEnv names the variables the request's connection's username and
	// password are set in, for a command that reads its credentials from its
	// environment. With it any connection type can be handed to the command;
	// without a request connection the variables are left unset.
	ConnectionEnv *ConnectionEnv `json:"connectionEnv,omitempty"`

	// connections are the request's connection as the command runs with it
	// (requestOptions): an aws one's credentials are written for the AWS CLI
	// and SDKs, in place of any the host has.
	connections connection.ExecConnections
	// public are the host's variables that hold no credential (given).
	public []string
	// sensitive are the credentials in the host's variables.
	sensitive []string
}

// requestOptions decodes the request's options and the connection, if any, the
// command runs with: any connection whose credentials connectionEnv names, else
// only an aws connection.
func requestOptions(ctx context.Context, req query.ProviderRequest) (ExecOptions, error) {
	opts, err := providerkit.DecodeOptions[ExecOptions](req.Options)
	if err != nil {
		return opts, err
	}
	opts.given(ctx)
	if req.Connection == "" {
		return opts, nil
	}
	resolved, err := ctx.HydrateConnectionByURL(req.Connection)
	if err != nil {
		return opts, fmt.Errorf("exec connection %s: %w", req.Connection, err)
	}
	if resolved == nil {
		return opts, fmt.Errorf("exec connection %s not found", req.Connection)
	}
	if opts.ConnectionEnv != nil {
		env, err := opts.ConnectionEnv.vars(req.Connection, resolved)
		opts.Env = append(opts.Env, env...)
		return opts, err
	}
	if !strings.EqualFold(resolved.Type, models.ConnectionTypeAWS) {
		return opts, fmt.Errorf("the exec provider runs a command with an aws connection, but %s is a %q connection", req.Connection, resolved.Type)
	}
	opts.connections = connection.ExecConnections{AWS: &connection.AWSConnection{ConnectionName: req.Connection}}
	return opts, nil
}

// ConnectionEnv maps a connection's credentials to environment variable names.
type ConnectionEnv struct {
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
}

// vars are the variables c names, set from the hydrated connection; a named
// credential the connection lacks is an error rather than an empty variable.
func (c ConnectionEnv) vars(ref string, conn *models.Connection) ([]types.EnvVar, error) {
	var env []types.EnvVar
	for _, field := range []struct{ name, variable, value string }{
		{"username", c.Username, conn.Username}, {"password", c.Password, conn.Password},
	} {
		if field.variable == "" {
			continue
		}
		if field.value == "" {
			return nil, fmt.Errorf("exec connection %s has no %s for %s", ref, field.name, field.variable)
		}
		env = append(env, types.EnvVar{Name: field.variable, ValueStatic: field.value})
	}
	return env, nil
}

func (o ExecOptions) format() string {
	if o.Format == "" {
		return formatAuto
	}
	return o.Format
}

// Validate refuses options the provider cannot run, before any process starts.
func (o ExecOptions) Validate() error {
	if o.Command == "" {
		return fmt.Errorf("exec command is required")
	}
	if !slices.Contains([]string{formatAuto, formatJSON, formatNDJSON}, o.format()) {
		return fmt.Errorf("unsupported exec format %q: want json, ndjson or auto", o.Format)
	}
	if o.Timeout == "" {
		return nil
	}
	timeout, err := time.ParseDuration(o.Timeout)
	if err != nil {
		return fmt.Errorf("invalid exec timeout %q: %w", o.Timeout, err)
	}
	if timeout <= 0 {
		return fmt.Errorf("exec timeout %q must be positive", o.Timeout)
	}
	return nil
}

func (execProvider) Execute(ctx context.Context, req query.ProviderRequest) ([]query.Row, error) {
	if err := enabled(); err != nil {
		return nil, err
	}
	opts, err := requestOptions(ctx, req)
	if err != nil {
		return nil, err
	}
	if opts.format() == formatNDJSON {
		return query.CollectRows(query.Rows(commandPages(ctx, opts, query.PageRequest{Limit: query.DefaultMaxPageSize})))
	}
	stdout, err := runCommand(ctx, opts, nil)
	if err != nil {
		return nil, err
	}
	rows, err := parseOutput(stdout, opts)
	if err != nil {
		return nil, fmt.Errorf("exec %q output: %w", opts.Command, err)
	}
	return rows, nil
}

func runCommand(ctx context.Context, opts ExecOptions, stdout io.Writer) (string, error) {
	runCtx := gocontext.Context(ctx)
	if opts.Timeout != "" {
		timeout, err := time.ParseDuration(opts.Timeout)
		if err != nil {
			return "", fmt.Errorf("invalid exec timeout %q: %w", opts.Timeout, err)
		}
		var cancel gocontext.CancelFunc
		runCtx, cancel = gocontext.WithTimeout(runCtx, timeout)
		defer cancel()
	}

	dir, cleanup, err := workingDir(opts.Dir)
	if err != nil {
		return "", fmt.Errorf("exec %q: %w", opts.Command, err)
	}
	defer cleanup()

	cmd := osexec.CommandContext(runCtx, opts.Command, opts.Args...)
	cmd.Stdout, cmd.Stderr = stdout, stderrFrom(ctx)
	var diagnostics diagnosticTail
	var captureLimit int
	if stdout != nil {
		captureLimit = maxReportedStderr
		if cmd.Stderr == nil {
			cmd.Stderr = &diagnostics
		} else {
			cmd.Stderr = io.MultiWriter(&diagnostics, cmd.Stderr)
		}
	}
	result, err := shell.RunCmd(ctx.Wrap(runCtx), shell.Exec{
		Connections:    opts.connections,
		EnvVars:        opts.Env,
		PublicEnv:      opts.public,
		Sensitive:      opts.sensitive,
		PassthroughEnv: opts.PassthroughEnv,
		Chroot:         dir,
		CaptureLimit:   captureLimit,
	}, cmd)
	if result != nil && stdout != nil {
		result.Stderr = string(diagnostics)
	}
	if err != nil {
		return "", commandError(opts, result, err)
	}
	if stdout == nil && opts.hasEnv() && strings.Contains(result.Stdout, shellRedactionMarker) {
		return "", fmt.Errorf("exec %q: stdout contains a value redacted by the shell runner because it matches an env or passthroughEnv value; the row data would be corrupted", opts.Command)
	}
	return result.Stdout, nil
}

func (o ExecOptions) hasEnv() bool {
	return len(o.Env) > 0 || len(o.PassthroughEnv) > 0 || len(o.sensitive) > 0
}

// workingDir is dir when set, else a fresh temporary directory that cleanup removes.
func workingDir(dir string) (string, func(), error) {
	if dir != "" {
		return dir, func() {}, nil
	}
	temp, err := os.MkdirTemp("", "commons-db-exec-")
	if err != nil {
		return "", nil, fmt.Errorf("create working directory: %w", err)
	}
	return temp, func() { _ = os.RemoveAll(temp) }, nil
}

func commandError(opts ExecOptions, result *shell.ExecDetails, err error) error {
	if result == nil {
		return fmt.Errorf("exec %q failed: %w", opts.Command, err)
	}
	stderr := result.Stderr
	if len(stderr) > maxReportedStderr {
		stderr = stderr[:maxReportedStderr] + "..."
	}
	return fmt.Errorf("exec %q failed with exit code %d: %w: %s", opts.Command, result.ExitCode, err, stderr)
}
