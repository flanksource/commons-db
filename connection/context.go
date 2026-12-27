package connection

import (
	"context"
	"fmt"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/types"
)

type ConnectionContext interface {
	context.Context
	HydrateConnectionByURL(connectionName string) (*models.Connection, error)
	GetEnvValueFromCache(env types.EnvVar, namespace string) (string, error)
	GetNamespace() string
}

func Get(ctx dbcontext.Context, connectionName string) (*models.Connection, error) {
	connection, err := dbcontext.FindConnectionByURL(ctx, connectionName)
	if err != nil {
		return nil, err
	} else if connection == nil {
		return nil, fmt.Errorf("connection (%s) not found", connectionName)
	}

	return dbcontext.HydrateConnection(ctx, connection)
}
