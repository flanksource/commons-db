//go:build !wasm

package connection

import (
	"encoding/base64"
	"fmt"

	"github.com/flanksource/commons-db/cloud/gcp"
	"github.com/flanksource/commons-db/context"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/rest"
)

// +kubebuilder:object:generate=true
type CNRMConnection struct {
	GKE GKEConnection `json:"gke" yaml:"gke"`

	ClusterResource          string `json:"clusterResource" yaml:"clusterResource"`
	ClusterResourceNamespace string `json:"clusterResourceNamespace" yaml:"clusterResourceNamespace"`
}

func (t *CNRMConnection) Populate(ctx ConnectionContext) error {
	return t.GKE.Populate(ctx)
}

func (t *CNRMConnection) RESTConfig(ctx context.Context, freshToken bool) (*rest.Config, error) {
	gkeConfig, err := t.GKE.RESTConfig(ctx, freshToken)
	if err != nil {
		return nil, fmt.Errorf("failed to create REST config for GKE: %w", err)
	}

	obj, err := t.clusterResource(ctx, gkeConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to get cluster resource: %w", err)
	}

	config, err := t.createRestConfigForClusterResource(ctx, freshToken, obj)
	if err != nil {
		return nil, fmt.Errorf("failed to create REST config for cluster resource: %w", err)
	}

	return config, nil
}

// clusterResource reads the ContainerCluster from the cluster that config
// reaches, where Config Connector keeps it.
func (t *CNRMConnection) clusterResource(ctx context.Context, config *rest.Config) (*unstructured.Unstructured, error) {
	api, err := KubernetesAPI(ctx, config)
	if err != nil {
		return nil, err
	}
	obj := &unstructured.Unstructured{}
	return obj, api.Get(ctx, &obj.Object, "apis", "container.cnrm.cloud.google.com", "v1beta1",
		"namespaces", t.ClusterResourceNamespace, "containerclusters", t.ClusterResource)
}

func (t *CNRMConnection) createRestConfigForClusterResource(ctx context.Context, freshToken bool, clusterObj *unstructured.Unstructured) (*rest.Config, error) {
	endpoint, found, err := unstructured.NestedString(clusterObj.Object, "status", "endpoint")
	if err != nil || !found {
		return nil, fmt.Errorf("failed to extract cluster endpoint from cluster resource: %w", err)
	}

	caCertB64, found, err := unstructured.NestedString(clusterObj.Object, "spec", "masterAuth", "clusterCaCertificate")
	if err != nil || !found {
		return nil, fmt.Errorf("failed to extract cluster CA certificate from cluster resource: %w", err)
	}

	ca, err := base64.URLEncoding.DecodeString(caCertB64)
	if err != nil {
		return nil, fmt.Errorf("unable to decode cluster CA certificate: %w", err)
	}

	token, err := t.GKE.Token(ctx, freshToken, gcp.ScopeCloudPlatform)
	if err != nil {
		return nil, fmt.Errorf("failed to get token for gke: %w", err)
	}

	return &rest.Config{
		Host: endpoint,
		TLSClientConfig: rest.TLSClientConfig{
			CAData: ca,
		},
		BearerToken: token.AccessToken,
	}, nil
}
