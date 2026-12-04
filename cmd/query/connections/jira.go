package connections

import (
	"context"
	"fmt"

	dbconnection "github.com/flanksource/commons-db/connection"
	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/jira"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/types"
)

// discoverJira tests a jira connection by calling GET /rest/api/3/myself
// through the jira client, so a rejected credential or an unreachable site
// fails the test rather than only a TCP dial.
func discoverJira(ctx context.Context, connectionContext dbcontext.Context, connection *models.Connection) (serverInfo, error) {
	identity, err := jira.Probe(ctx, connectionContext, *connection)
	if err != nil {
		return serverInfo{}, err
	}
	return serverInfo{
		Product: "Jira",
		User:    identity.DisplayName,
		Details: nonEmptyDetails(map[string]string{"site": identity.Site, "accountId": identity.AccountID, "email": identity.Email}),
	}, nil
}

// validateJiraConnection checks a jira connection's site before it is saved.
// An edit may leave a credential blank to keep the stored one, so the
// credentials are checked by the test, which runs on the stored connection.
func validateJiraConnection(candidate *models.Connection) error {
	var conn dbconnection.JiraConnection
	if err := conn.FromModel(*candidate); err != nil {
		return err
	}
	var site types.EnvVar
	if err := site.Scan(conn.URL); err != nil {
		return err
	}
	if conn.URL == "" || site.ValueFrom != nil {
		return nil
	}
	if _, err := conn.Site(); err != nil {
		return fmt.Errorf("invalid jira connection: %w", err)
	}
	return nil
}
