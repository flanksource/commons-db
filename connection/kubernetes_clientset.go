//go:build !wasm

package connection

import (
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/flanksource/commons-db/context"
)

// clientset adds a client-go clientset to a RESTConfig's answer. A connection
// that names no cluster has neither.
func clientset(config *rest.Config, err error) (kubernetes.Interface, *rest.Config, error) {
	if err != nil || config == nil {
		return nil, nil, err
	}
	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, config, err
	}
	return client, config, nil
}

// Populate is RESTConfig with a clientset for it.
func (t KubeconfigConnection) Populate(ctx context.Context) (kubernetes.Interface, *rest.Config, error) {
	return clientset(t.RESTConfig(ctx))
}

// Populate is RESTConfig with a clientset for it.
func (t KubernetesConnection) Populate(ctx context.Context, freshToken bool) (kubernetes.Interface, *rest.Config, error) {
	return clientset(t.RESTConfig(ctx, freshToken))
}

// KubernetesClient is RESTConfig with a clientset for it.
func (t *EKSConnection) KubernetesClient(ctx context.Context, freshToken bool) (kubernetes.Interface, *rest.Config, error) {
	return clientset(t.RESTConfig(ctx, freshToken))
}

// KubernetesClient is RESTConfig with a clientset for it.
func (t *GKEConnection) KubernetesClient(ctx context.Context, freshToken bool) (kubernetes.Interface, *rest.Config, error) {
	return clientset(t.RESTConfig(ctx, freshToken))
}

// KubernetesClient is RESTConfig with a clientset for it.
func (t *CNRMConnection) KubernetesClient(ctx context.Context, freshToken bool) (kubernetes.Interface, *rest.Config, error) {
	return clientset(t.RESTConfig(ctx, freshToken))
}
