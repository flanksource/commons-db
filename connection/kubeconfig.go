package connection

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/flanksource/commons-db/context"
	dutyKubernetes "github.com/flanksource/commons-db/kubernetes"
	"github.com/flanksource/commons-db/types"
	"k8s.io/client-go/rest"
)

const DefaultKubernetesMaxResources = 20

// KubernetesMaxResources resolves the resource-discovery cap stored on a
// Kubernetes connection. An unnamed ambient connection and an unset property
// both use the documented default.
func KubernetesMaxResources(ctx context.Context, connectionName string) (int, error) {
	if connectionName == "" {
		return DefaultKubernetesMaxResources, nil
	}
	model, err := ctx.HydrateConnectionByURL(connectionName)
	if err != nil {
		return 0, err
	}
	if model == nil {
		return 0, fmt.Errorf("connection[%s] not found", connectionName)
	}
	raw := strings.TrimSpace(model.Properties["max_resources"])
	if raw == "" {
		return DefaultKubernetesMaxResources, nil
	}
	limit, err := strconv.Atoi(raw)
	if err != nil || limit <= 0 {
		return 0, fmt.Errorf("connection[%s] property max_resources must be a positive integer, got %q", connectionName, raw)
	}
	return limit, nil
}

// KubernetesNamespace is the namespace a Kubernetes connection scopes its reads
// to (context.KubeNamespaceProperty), or "" for an unnamed ambient connection
// and one that leaves the namespace open.
func KubernetesNamespace(ctx context.Context, connectionName string) (string, error) {
	if connectionName == "" {
		return "", nil
	}
	model, err := ctx.HydrateConnectionByURL(connectionName)
	if err != nil {
		return "", err
	}
	if model == nil {
		return "", fmt.Errorf("connection[%s] not found", connectionName)
	}
	return strings.TrimSpace(model.Properties[context.KubeNamespaceProperty]), nil
}

// +kubebuilder:object:generate=true
type KubeconfigConnection struct {
	// Connection name to populate kubeconfig
	ConnectionName string        `json:"connection,omitempty" yaml:"connection,omitempty"`
	Kubeconfig     *types.EnvVar `json:"kubeconfig,omitempty" yaml:"kubeconfig,omitempty"`
	Kubecontext    string        `json:"kubecontext,omitempty" yaml:"kubecontext,omitempty"`
	KubeconfigPath string        `json:"kubeconfigPath,omitempty" yaml:"kubeconfigPath,omitempty"`
}

// RESTConfig is how to reach the connection's cluster, and as whom. It makes no
// client, so it also works in a WebAssembly build: pass it to KubernetesAPI.
func (t KubeconfigConnection) RESTConfig(ctx context.Context) (*rest.Config, error) {
	if t.ConnectionName != "" {
		connection, err := ctx.HydrateConnectionByURL(t.ConnectionName)
		if err != nil {
			return nil, err
		} else if connection == nil {
			return nil, fmt.Errorf("connection[%s] not found", t.ConnectionName)
		}

		// Assigned rather than written through: a caller naming a connection has
		// no kubeconfig of its own, so there is no EnvVar here to overwrite.
		t.Kubeconfig = &types.EnvVar{ValueStatic: connection.Certificate}
		t.Kubecontext = connection.Properties[context.KubeContextProperty]
		t.KubeconfigPath = connection.Properties[context.KubeconfigProperty]
	}
	if t.KubeconfigPath != "" {
		if t.Kubeconfig != nil && !t.Kubeconfig.IsEmpty() {
			return nil, fmt.Errorf("specify a kubeconfig file or certificate, not both")
		}
		return dutyKubernetes.Options{Kubeconfig: t.KubeconfigPath, Kubecontext: t.Kubecontext}.RESTConfig()
	}

	if t.Kubeconfig != nil && !t.Kubeconfig.IsEmpty() {
		if v, err := ctx.GetEnvValueFromCache(*t.Kubeconfig, ctx.GetNamespace()); err != nil {
			return nil, err
		} else {
			t.Kubeconfig.ValueStatic = v
		}

		return dutyKubernetes.Options{Config: []byte(t.Kubeconfig.ValueStatic), Kubecontext: t.Kubecontext}.RESTConfig()
	}
	if t.Kubecontext != "" {
		return dutyKubernetes.Options{Kubecontext: t.Kubecontext}.RESTConfig()
	}

	return ambientCluster(ctx)
}
