//go:build !wasm

package connection

import (
	"encoding/json"
	"fmt"

	"github.com/flanksource/commons-db/context"
	dutyKubernetes "github.com/flanksource/commons-db/kubernetes"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons/hash"
	"github.com/samber/lo"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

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

// RESTConfig is how to reach the connection's cluster, and as whom, or nil when
// it names none.
func (t KubernetesConnection) RESTConfig(ctx context.Context, freshToken bool) (*rest.Config, error) {
	ctx.Counter("kubernetes_connection_populated", "connection", t.Hash()).Add(1)

	if config, err := t.KubeconfigConnection.RESTConfig(ctx); err != nil {
		return nil, fmt.Errorf("failed to populate kube config connection: %w", err)
	} else if config != nil {
		return config, nil
	}

	if t.GKE != nil {
		if err := t.GKE.Populate(ctx); err != nil {
			return nil, err
		}

		return t.GKE.RESTConfig(ctx, freshToken)
	}

	if t.EKS != nil {
		if err := t.EKS.Populate(ctx); err != nil {
			return nil, err
		}

		return t.EKS.RESTConfig(ctx, freshToken)
	}

	if t.CNRM != nil {
		if err := t.CNRM.Populate(ctx); err != nil {
			return nil, err
		}

		return t.CNRM.RESTConfig(ctx, freshToken)
	}

	return nil, nil
}
