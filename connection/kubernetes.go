//go:build !wasm

package connection

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/flanksource/commons-db/context"
	dutyKubernetes "github.com/flanksource/commons-db/kubernetes"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/types"
	"github.com/flanksource/commons/hash"
	"github.com/samber/lo"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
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

func (t KubeconfigConnection) Populate(ctx context.Context) (kubernetes.Interface, *rest.Config, error) {
	if t.ConnectionName != "" {
		connection, err := ctx.HydrateConnectionByURL(t.ConnectionName)
		if err != nil {
			return nil, nil, err
		} else if connection == nil {
			return nil, nil, fmt.Errorf("connection[%s] not found", t.ConnectionName)
		}

		// Assigned rather than written through: a caller naming a connection has
		// no kubeconfig of its own, so there is no EnvVar here to overwrite.
		t.Kubeconfig = &types.EnvVar{ValueStatic: connection.Certificate}
		t.Kubecontext = connection.Properties[context.KubeContextProperty]
		t.KubeconfigPath = connection.Properties[context.KubeconfigProperty]
	}
	if t.KubeconfigPath != "" {
		if t.Kubeconfig != nil && !t.Kubeconfig.IsEmpty() {
			return nil, nil, fmt.Errorf("specify a kubeconfig file or certificate, not both")
		}
		return kubernetesClient(dutyKubernetes.Options{Kubeconfig: t.KubeconfigPath, Kubecontext: t.Kubecontext})
	}

	if t.Kubeconfig != nil && !t.Kubeconfig.IsEmpty() {
		if v, err := ctx.GetEnvValueFromCache(*t.Kubeconfig, ctx.GetNamespace()); err != nil {
			return nil, nil, err
		} else {
			t.Kubeconfig.ValueStatic = v
		}

		return kubernetesClient(dutyKubernetes.Options{Config: []byte(t.Kubeconfig.ValueStatic), Kubecontext: t.Kubecontext})
	}
	if t.Kubecontext != "" {
		return kubernetesClient(dutyKubernetes.Options{Kubecontext: t.Kubecontext})
	}

	// No connection and no kubeconfig means "use the ambient cluster" —
	// $KUBECONFIG, ~/.kube/config, or the in-cluster service account.
	clientset, restConfig, err := dutyKubernetes.NewClient(ctx.Logger)
	if err != nil {
		return nil, nil, err
	}

	return clientset, restConfig, nil
}

// +kubebuilder:object:generate=true
type KubernetesConnection struct {
	KubeconfigConnection `json:",inline" yaml:",inline"`

	EKS  *EKSConnection  `json:"eks,omitempty" yaml:"eks,omitempty"`
	GKE  *GKEConnection  `json:"gke,omitempty" yaml:"gke,omitempty"`
	CNRM *CNRMConnection `json:"cnrm,omitempty" yaml:"cnrm,omitempty"`
}

// String returns a human readable string representation of the KubernetesConnection
func (c KubernetesConnection) String() string {
	if c.ConnectionName != "" {
		return "connection:" + c.ConnectionName
	}
	if c.Kubeconfig != nil {
		if c.Kubeconfig.ValueStatic != "" {
			config, err := clientcmd.Load([]byte(c.Kubeconfig.ValueStatic))
			if err == nil {
				name, _ := dutyKubernetes.GetClusterNameFromKubeconfig(config)
				return name

			}
		}
		return "kubeconfig:" + c.Kubeconfig.String()
	}
	if c.EKS != nil {
		return fmt.Sprintf("eks:%s", c.EKS.Cluster)
	}
	if c.GKE != nil {
		return fmt.Sprintf("gke:%s", c.GKE.Cluster)
	}
	if c.CNRM != nil {
		return fmt.Sprintf("cnrm:%s", c.CNRM.ClusterResource)
	}
	return "kubeconfig"

}

// Hash returns a unique identifier of a KubernetesConnection, suitable for caching
func (c KubernetesConnection) Hash() string {
	data, err := json.Marshal(c)
	if err != nil {
		return hash.Sha256Hex(c.String())
	}
	// Hash is used in cache keys and metric labels. Never return the serialized
	// connection itself: kubeconfigs and cloud connection models can contain
	// static credential material.
	return hash.Sha256Hex(string(data))
}

func (c KubernetesConnection) CanExpire() bool {
	return c.EKS != nil ||
		c.GKE != nil ||
		c.CNRM != nil ||
		lo.FromPtr(c.Kubeconfig).ValueFrom != nil
}

func (t KubernetesConnection) ToModel() models.Connection {
	return models.Connection{
		Type:        models.ConnectionTypeKubernetes,
		Certificate: lo.FromPtr(t.Kubeconfig).String(),
		Properties:  map[string]string{context.KubeContextProperty: t.Kubecontext, context.KubeconfigProperty: t.KubeconfigPath},
	}
}

func (t KubernetesConnection) Populate(ctx context.Context, freshToken bool) (kubernetes.Interface, *rest.Config, error) {
	ctx.Counter("kubernetes_connection_populated", "connection", t.Hash()).Add(1)

	if clientset, restConfig, err := t.KubeconfigConnection.Populate(ctx); err != nil {
		return nil, nil, fmt.Errorf("failed to populate kube config connection: %w", err)
	} else if clientset != nil {
		return clientset, restConfig, nil
	}

	if t.GKE != nil {
		if err := t.GKE.Populate(ctx); err != nil {
			return nil, nil, err
		}

		return t.GKE.KubernetesClient(ctx, freshToken)
	}

	if t.EKS != nil {
		if err := t.EKS.Populate(ctx); err != nil {
			return nil, nil, err
		}

		return t.EKS.KubernetesClient(ctx, freshToken)
	}

	if t.CNRM != nil {
		if err := t.CNRM.Populate(ctx); err != nil {
			return nil, nil, err
		}

		return t.CNRM.KubernetesClient(ctx, freshToken)
	}

	return nil, nil, nil
}
