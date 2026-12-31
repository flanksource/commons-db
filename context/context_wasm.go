package context

import (
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/flanksource/commons-db/k8s/light"
	"github.com/flanksource/commons-db/kubernetes"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/types"
)

// onePassword is nil: only a context's OnePasswordReader reads 1Password.
var onePassword onePasswordClient

func runOnePasswordCommand(Context, string, ...string) ([]byte, error) {
	return nil, fmt.Errorf("read 1password without a reader: %w: attach one with WithOnePasswordReader", ErrWebAssembly)
}

func fillGitCredential(Context, types.GitCredentialReference) ([]byte, error) {
	return nil, fmt.Errorf("run git: %w", ErrWebAssembly)
}

func readKeychain(types.KeychainReference) (string, error) {
	return "", fmt.Errorf("read a keychain: %w", ErrWebAssembly)
}

func (k Context) wrapKubernetes(wrapped Context) Context {
	for _, key := range []any{localClientKey{}, kubeContextClientsKey{}, clusterScopeKey{}} {
		if value := k.Value(key); value != nil {
			wrapped = wrapped.WithValue(key, value)
		}
	}
	return wrapped
}

type localClient = light.Client
type localClientKey struct{}
type kubeContextClientsKey struct{}
type KubeContextClients func(kubernetes.Options) (*light.Client, error)

var clusterSequence atomic.Uint64

// WithKubeContextClients lets the host resolve kubeconfig and kubecontext properties.
func (k Context) WithKubeContextClients(clients KubeContextClients) Context {
	if clients == nil {
		panic("kubernetes client factory required")
	}
	scope, _ := k.Value(clusterScopeKey{}).(string)
	return k.WithValue(kubeContextClientsKey{}, clients).WithValue(clusterScopeKey{}, fmt.Sprintf("%s:factory-%d", scope, clusterSequence.Add(1)))
}

func (k Context) WithLocalKubernetes(client *light.Client) Context {
	if client == nil {
		panic("kubernetes client required")
	}
	scope, _ := k.Value(clusterScopeKey{}).(string)
	return k.WithValue(localClientKey{}, client).WithValue(clusterScopeKey{}, scope+":"+client.CacheScope())
}

func (k Context) WithConnectionKubernetes(connection *models.Connection) (Context, error) {
	opts := kubernetes.Options{Kubeconfig: connection.Properties[KubeconfigProperty], Kubecontext: connection.Properties[KubeContextProperty]}
	if !opts.Explicit() {
		return k, nil
	}
	clients, ok := k.Value(kubeContextClientsKey{}).(KubeContextClients)
	if !ok {
		return k, fmt.Errorf("connection %q requires WithKubeContextClients: %w", connection.Name, ErrWebAssembly)
	}
	client, err := clients(opts)
	if err != nil {
		return k, fmt.Errorf("connection %q: %w", connection.Name, err)
	}
	if client == nil {
		return k, fmt.Errorf("connection %q: no kubernetes client returned", connection.Name)
	}
	return k.insideConnection(k.WithLocalKubernetes(client)), nil
}

func localKubernetesCacheScope(k Context) (*light.Client, string, error) {
	client, ok := k.Value(localClientKey{}).(*light.Client)
	if !ok {
		return nil, "", fmt.Errorf("attach a kubernetes client with WithLocalKubernetes: %w", ErrWebAssembly)
	}
	return client, client.CacheScope(), nil
}

func (k Context) LocalKubernetes() (*light.Client, error) {
	client, _, err := localKubernetesCacheScope(k)
	return client, err
}

func expandProxyURL(_ Context, _ workloadURL) (string, error) {
	return "", fmt.Errorf("proxy:// url: %w", ErrWebAssembly)
}

func expandPortForwardURL(_ Context, _ workloadURL) (string, error) {
	return "", fmt.Errorf("portforward:// url: %w", ErrWebAssembly)
}

// templateConnection refuses the fields the template engine would render,
// rather than using a URL whose $(password) is still a placeholder.
func templateConnection(connection *models.Connection, _ map[string]any) error {
	templated := func(value string) bool { return strings.Contains(value, "{{") || strings.Contains(value, "$(") }
	if templated(connection.URL) {
		return fmt.Errorf("connection %q: a template in its url: %w", connection.Name, ErrWebAssembly)
	}
	for name, value := range connection.Properties {
		if templated(value) {
			return fmt.Errorf("connection %q: a template in its property %s: %w", connection.Name, name, ErrWebAssembly)
		}
	}
	return nil
}
