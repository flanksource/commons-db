package kubernetes

import (
	"fmt"
	"net/http"

	"github.com/flanksource/commons-db/k8s/light"
	"k8s.io/client-go/rest"
)

type APIClient = light.Client

func NewAPIClient(config *rest.Config, transport http.RoundTripper) (*light.Client, error) {
	server, _, err := rest.DefaultServerUrlFor(config)
	if err != nil {
		return nil, fmt.Errorf("kubernetes api server address: %w", err)
	}
	return light.New(server.String(), transport, config.Timeout)
}
