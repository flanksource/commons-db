//go:build !wasm

package kubernetes

import (
	"os"

	"github.com/flanksource/commons/logger"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func NewClient(log logger.Logger, kubeconfigPaths ...string) (kubernetes.Interface, *rest.Config, error) {
	return newClientset(AmbientConfig(log, kubeconfigPaths...))
}

func NewClientWithConfig(_ logger.Logger, kubeConfig []byte) (kubernetes.Interface, *rest.Config, error) {
	return newClientset(configFromKubeconfig(kubeConfig))
}

func newClientset(config *rest.Config, err error) (kubernetes.Interface, *rest.Config, error) {
	if err != nil {
		return nil, nil, err
	}
	client, err := kubernetes.NewForConfig(config)
	return client, config, err
}

func NewClientFromPathOrConfig(
	logger logger.Logger,
	kubeconfigOrPath string,
) (kubernetes.Interface, *rest.Config, error) {
	if _, pathErr := os.Stat(kubeconfigOrPath); pathErr == nil {
		return NewClient(logger, kubeconfigOrPath)
	}
	return NewClientWithConfig(logger, []byte(kubeconfigOrPath))
}
