package connection

import (
	"fmt"

	"k8s.io/client-go/rest"

	"github.com/flanksource/commons-db/context"
)

func ambientCluster(context.Context) (*rest.Config, error) {
	return nil, fmt.Errorf("a kubernetes connection that names no cluster: %w", context.ErrWebAssembly)
}
