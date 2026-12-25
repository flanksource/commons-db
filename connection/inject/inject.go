//go:build !wasm

// Package inject turns connections into what a command needs to use them: its
// environment, private files, or the headers a proxy adds for it.
package inject

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/flanksource/commons-db/connection"
	"github.com/flanksource/commons-db/connection/plugin"
	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/types"
)

// Use is one connection a command uses.
type Use struct {
	// Reference is the connection, as the context resolves it.
	Reference string
	// Connection is used in place of what Reference resolves to, such as a
	// temporary credential for it.
	Connection *models.Connection
	// Mode is who holds the credential; "" is ModeDirect.
	Mode plugin.Mode
	// Env sets these variables to fields of the connection (Field), instead of
	// the variables its type sets by itself.
	Env map[string]string
}

type Options struct {
	// Dir is a directory private to the command. Files go beneath it.
	Dir string
	// BaseEnv is the environment of a login a connection's setup runs, such as
	// az login. It is not part of the Result.
	BaseEnv []string
	// Target is where the command runs; "" is TargetHost.
	Target plugin.Target
	// Cluster is the Kubernetes context of the cluster a runner is in, as this
	// host names it; "" when it is not known.
	Cluster string
	Plugins *plugin.Registry
}

// Result is what the command is given.
type Result struct {
	Env map[string]string
	// PathVars are the variables of Env that name a file or directory beneath
	// Options.Dir: running the command elsewhere means copying it.
	PathVars []string
	// Headers and Kubernetes are the ModeProxied credentials, for a proxy to
	// hold and never for the command.
	Headers    []Header
	Kubernetes *connection.KubernetesConnection
	// Sensitive are the credential values in Env, to redact from output.
	Sensitive []string

	cleanups []func() error
}

// Cleanup removes the files. It is safe to call more than once.
func (r *Result) Cleanup() error {
	if r == nil {
		return nil
	}
	cleanups := r.cleanups
	r.cleanups = nil
	var problems []error
	for _, cleanup := range slices.Backward(cleanups) {
		problems = append(problems, cleanup())
	}
	return errors.Join(problems...)
}

// Prepare is the uses' credentials for one command. Two uses that set the same
// variable are an error, since the command would see only one of them. On an
// error nothing is left behind.
func Prepare(ctx dbcontext.Context, options Options, uses []Use) (*Result, error) {
	if !filepath.IsAbs(options.Dir) {
		return nil, fmt.Errorf("inject connections: the private directory %q is not an absolute path", options.Dir)
	}
	result := &Result{Env: map[string]string{}}
	owners := map[string]string{}
	for _, use := range uses {
		if err := result.add(ctx, options, use, owners); err != nil {
			return nil, errors.Join(fmt.Errorf("connection %s: %w", use.Reference, err), result.Cleanup())
		}
	}
	slices.Sort(result.PathVars)
	return result, nil
}

func (r *Result) add(ctx dbcontext.Context, options Options, use Use, owners map[string]string) error {
	prepared, err := prepare(ctx, options, use)
	if prepared != nil {
		r.cleanups = append(r.cleanups, prepared.cleanups...)
	}
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(prepared.Env)) {
		if owner, ok := owners[name]; ok {
			return fmt.Errorf("it sets %s, as connection %s does: map one of them to another variable with env", name, owner)
		}
		owners[name] = use.Reference
		r.Env[name] = prepared.Env[name]
	}
	if prepared.Kubernetes != nil {
		if r.Kubernetes != nil {
			return errors.New("only one kubernetes connection can be proxied to a command")
		}
		r.Kubernetes = prepared.Kubernetes
	}
	r.PathVars = append(r.PathVars, prepared.PathVars...)
	r.Headers = append(r.Headers, prepared.Headers...)
	r.Sensitive = append(r.Sensitive, prepared.Sensitive...)
	return nil
}

func prepare(ctx dbcontext.Context, options Options, use Use) (*Result, error) {
	if use.Mode != "" && use.Mode != plugin.ModeDirect && use.Mode != plugin.ModeProxied {
		return nil, fmt.Errorf("mode %q is neither %s nor %s", use.Mode, plugin.ModeDirect, plugin.ModeProxied)
	}
	if use.Mode == plugin.ModeProxied && options.Target == plugin.TargetRunner {
		return nil, errors.New("mode: proxied is not available on a runner, which cannot reach this host's proxy")
	}
	if use.Mode == plugin.ModeProxied && len(use.Env) > 0 {
		return nil, errors.New("env maps credentials into the command, which mode: proxied keeps from it")
	}
	// A plugin is not asked for a proxied one: what it answers goes to the command.
	if reference, ok := options.Plugins.Owns(use.Reference); ok && use.Mode != plugin.ModeProxied && reference.Child == "" && len(use.Env) == 0 && use.Connection == nil {
		return pluginInjection(ctx, options, use)
	}
	raw := use.Connection
	if raw == nil {
		var err error
		if raw, err = dbcontext.FindConnectionByURL(ctx, use.Reference); err != nil {
			return nil, err
		}
		if raw == nil {
			if err := options.Plugins.Missing(use.Reference); err != nil {
				return nil, err
			}
			return nil, errors.New("it was not found")
		}
	}
	if use.Mode == plugin.ModeProxied {
		return proxied(ctx, raw)
	}
	if len(use.Env) > 0 {
		return mapped(ctx, raw, use.Env)
	}
	return direct(ctx, options, raw)
}

// pluginInjection is what the plugin of a type commons-db does not know says a
// command needs, its files written beneath options.Dir.
func pluginInjection(ctx dbcontext.Context, options Options, use Use) (*Result, error) {
	request := plugin.InjectRequest{Ref: use.Reference, Mode: plugin.ModeDirect, Target: options.Target, Cluster: options.Cluster}
	if request.Target == "" {
		request.Target = plugin.TargetHost
	}
	injection, err := options.Plugins.Inject(ctx, request)
	if err != nil {
		return nil, err
	}
	result := &Result{Env: map[string]string{}}
	var dir string
	if len(injection.Files) > 0 {
		if dir, err = os.MkdirTemp(options.Dir, "connection-"); err != nil {
			return nil, err
		}
		result.cleanups = append(result.cleanups, func() error { return os.RemoveAll(dir) })
		for _, file := range injection.Files {
			if err := writeFile(dir, file); err != nil {
				return result, err
			}
		}
	}
	for name, value := range injection.Env {
		if strings.Contains(value, plugin.DirPlaceholder) {
			if dir == "" {
				return result, fmt.Errorf("the plugin points %s at a file it did not send", name)
			}
			value = strings.ReplaceAll(value, plugin.DirPlaceholder, dir)
			result.PathVars = append(result.PathVars, name)
		}
		result.Env[name] = value
	}
	for _, name := range injection.Sensitive {
		value, ok := result.Env[name]
		if !ok {
			return result, fmt.Errorf("the plugin says %s holds a credential, and does not set it", name)
		}
		if value != "" {
			result.Sensitive = append(result.Sensitive, value)
		}
	}
	return result, nil
}

func writeFile(dir string, file plugin.File) error {
	if !filepath.IsLocal(file.Path) {
		return fmt.Errorf("the plugin sent a file outside its directory: %q", file.Path)
	}
	path := filepath.Join(dir, file.Path)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, file.Content, 0o600)
}

// direct is the variables raw's type sets by itself.
func direct(ctx dbcontext.Context, options Options, raw *models.Connection) (*Result, error) {
	const own = "connection://inject/connection"
	kubeconfig := connection.KubeconfigConnection{ConnectionName: own}
	if accessTokenOnly(raw) {
		if raw.Type == models.ConnectionTypeGCP {
			return mapped(ctx, raw, map[string]string{"CLOUDSDK_AUTH_ACCESS_TOKEN": "password", "GOOGLE_OAUTH_ACCESS_TOKEN": "password"})
		}
		return nil, errors.New("az cannot sign in with a temporary azure token: name the variable the command reads it from, such as env: {AZURE_TOKEN: password}")
	}
	switch raw.Type {
	case models.ConnectionTypeKubernetes:
		return setup(ctx, options, raw, connection.ExecConnections{Kubernetes: &connection.KubernetesConnection{KubeconfigConnection: kubeconfig}})
	case models.ConnectionTypeAWS:
		return setup(ctx, options, raw, connection.ExecConnections{AWS: &connection.AWSConnection{ConnectionName: own}})
	case models.ConnectionTypeGCP:
		return setup(ctx, options, raw, connection.ExecConnections{GCP: &connection.GCPConnection{ConnectionName: own}})
	case models.ConnectionTypeAzure:
		if options.Target == plugin.TargetRunner {
			return nil, errors.New("an azure connection signs in on this host, which a runner cannot use: resolve it there with runsOn: remote")
		}
		return setup(ctx, options, raw, connection.ExecConnections{Azure: &connection.AzureConnection{ConnectionName: own}})
	case models.ConnectionTypeOpenSearch, models.ConnectionTypeElasticSearch:
		return setup(ctx, options, raw, connection.ExecConnections{OpenSearch: &connection.OpenSearchConnection{ConnectionName: own}})
	case models.ConnectionTypeSQLServer, models.ConnectionTypePostgres:
		return sqlEnv(ctx, raw)
	case models.ConnectionTypeGithub:
		return mapped(ctx, raw, map[string]string{"GITHUB_TOKEN": "password", "GH_TOKEN": "password"})
	}
	return nil, fmt.Errorf("a %s connection sets no variables by itself: name the ones the command reads, such as env: {TOKEN: password}", raw.Type)
}

// accessTokenOnly reports whether raw is a temporary Azure or Google credential:
// an access token, without the service principal or key a stored one has.
func accessTokenOnly(raw *models.Connection) bool {
	return (raw.Type == models.ConnectionTypeAzure || raw.Type == models.ConnectionTypeGCP) &&
		raw.Password != "" && raw.Username == "" && raw.Certificate == ""
}

// setup runs connection.SetupConnection for raw alone, so what it sets can be
// told apart from what another connection does.
func setup(ctx dbcontext.Context, options Options, raw *models.Connection, connections connection.ExecConnections) (*Result, error) {
	next := ctx.ConnectionResolver()
	resolving := ctx.WithConnectionResolver(func(ctx dbcontext.Context, reference string) (*models.Connection, error) {
		if reference == "connection://inject/connection" {
			return clone(raw), nil
		}
		if next == nil {
			return nil, nil
		}
		return next(ctx, reference)
	})
	cmd := &exec.Cmd{Dir: options.Dir, Env: slices.Clone(options.BaseEnv)}
	prepared, err := connection.SetupConnection(resolving, connections, cmd)
	if err != nil {
		return nil, err
	}
	result := &Result{Env: map[string]string{}, cleanups: []func() error{prepared.Cleanup}}
	// One entry is dropped for each of BaseEnv, so a variable the connection sets
	// to the value the host already has is still kept.
	given := slices.Clone(options.BaseEnv)
	for _, entry := range cmd.Env {
		if at := slices.Index(given, entry); at >= 0 {
			given = slices.Delete(given, at, at+1)
			continue
		}
		name, value, _ := strings.Cut(entry, "=")
		result.Env[name] = value
		if strings.HasPrefix(value, options.Dir+string(filepath.Separator)) {
			result.PathVars = append(result.PathVars, name)
		}
	}
	if password := result.Env["OPENSEARCH_PASSWORD"]; password != "" {
		result.Sensitive = append(result.Sensitive, password)
	}
	return result, nil
}

func clone(raw *models.Connection) *models.Connection {
	copied := *raw
	copied.Properties, copied.Secrets = maps.Clone(raw.Properties), maps.Clone(raw.Secrets)
	return &copied
}

func proxied(ctx dbcontext.Context, raw *models.Connection) (*Result, error) {
	hydrated, err := dbcontext.HydrateConnection(ctx, clone(raw))
	if err != nil {
		return nil, err
	}
	if hydrated.Type == models.ConnectionTypeKubernetes {
		return &Result{Kubernetes: &connection.KubernetesConnection{KubeconfigConnection: connection.KubeconfigConnection{
			Kubeconfig:  &types.EnvVar{ValueStatic: hydrated.Certificate},
			Kubecontext: hydrated.Properties[dbcontext.KubeContextProperty], KubeconfigPath: hydrated.Properties[dbcontext.KubeconfigProperty],
		}}}, nil
	}
	headers, err := Headers(hydrated)
	return &Result{Headers: headers}, err
}
