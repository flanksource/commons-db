package jira

import (
	"context"
	"fmt"
	"strings"

	"github.com/flanksource/commons-db/connection"
	"github.com/flanksource/commons-db/models"
)

// Identity is who a connection authenticates as, read from /myself.
type Identity struct {
	AccountID   string `json:"accountId"`
	DisplayName string `json:"displayName"`
	Email       string `json:"emailAddress"`
	// Site is the Jira site the connection reaches.
	Site string `json:"-"`
}

// inNamespace resolves value references in the namespace of the connection
// that holds them rather than the caller's.
type inNamespace struct {
	connection.ConnectionContext
	namespace string
}

func (n inNamespace) GetNamespace() string { return n.namespace }

// Probe tests a stored jira connection by calling GET /rest/api/3/myself. Its
// value references resolve through resolver in the connection's namespace.
func Probe(ctx context.Context, resolver connection.ConnectionContext, model models.Connection) (Identity, error) {
	var conn connection.JiraConnection
	if err := conn.FromModel(model); err != nil {
		return Identity{}, err
	}
	if err := conn.Hydrate(inNamespace{resolver, model.Namespace}); err != nil {
		return Identity{}, err
	}
	client, err := NewClient(ctx, conn)
	if err != nil {
		return Identity{}, err
	}
	return client.identity(ctx)
}

func (c *Client) identity(ctx context.Context) (Identity, error) {
	var identity Identity
	if err := c.JSON(ctx, RequestOptions{Path: "/myself"}, &identity); err != nil {
		return Identity{}, err
	}
	if strings.TrimSpace(identity.AccountID) == "" {
		return Identity{}, fmt.Errorf("jira myself response has no account ID")
	}
	identity.Site = c.Site()
	return identity, nil
}
