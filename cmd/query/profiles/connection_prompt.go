package profiles

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/flanksource/clicky"
	"github.com/flanksource/clicky/api"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/schema"
	"golang.org/x/term"
)

// interactiveTerminal reports whether someone is at a terminal to answer a
// prompt: input from it, and a stderr to draw the prompt on. Output may still be
// piped, so `query <profile> > rows.json` can ask before it writes.
func interactiveTerminal() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stderr.Fd()))
}

// promptConnection asks which connection to run a profile against when the
// profile leaves it to the caller and the run named none.
func (s *Service) promptConnection(ctx context.Context, profile query.Profile) (string, error) {
	candidates, err := s.callerConnections(profile)
	if err != nil {
		return "", err
	}
	chosen, ok := clicky.PromptSelectCtx(ctx, candidates, clicky.PromptSelectOptions[*models.Connection]{
		Title: fmt.Sprintf("Connection for %s", profile.Name),
		Render: func(connection *models.Connection) api.Textable {
			return api.Text{Content: connectionReference(connection)}.
				Append("  "+connection.Type, "text-muted")
		},
	})
	if !ok {
		return "", fmt.Errorf("no connection chosen for profile %q; pass --connection", profile.Name)
	}
	return connectionReference(chosen), nil
}

// callerConnections are the connections a profile's provider can run against,
// ordered by reference.
func (s *Service) callerConnections(profile query.Profile) ([]*models.Connection, error) {
	types, ok := schema.ProviderConnectionTypes(profile.Provider.Type)
	if !ok {
		return nil, fmt.Errorf("profile %q: provider %q takes no stored connection", profile.Name, profile.Provider.Type)
	}
	if s.listConnections == nil {
		return nil, fmt.Errorf("profile %q: listing connections is not configured", profile.Name)
	}
	listed, err := s.listConnections(types)
	if err != nil {
		return nil, fmt.Errorf("profile %q: list connections: %w", profile.Name, err)
	}
	// File connections come back whatever their type, so the list is narrowed
	// here rather than trusted.
	candidates := slices.DeleteFunc(slices.Clone(listed), func(connection *models.Connection) bool {
		return !slices.Contains(types, connection.Type)
	})
	if len(candidates) == 0 {
		return nil, fmt.Errorf("profile %q needs a connection of type %s and none exists; add one with `query connection create`",
			profile.Name, strings.Join(types, " or "))
	}
	slices.SortFunc(candidates, func(a, b *models.Connection) int {
		return strings.Compare(connectionReference(a), connectionReference(b))
	})
	return candidates, nil
}

// connectionReference is how a connection is named on the command line.
func connectionReference(connection *models.Connection) string {
	if connection.Namespace == "" {
		return "connection://" + connection.Name
	}
	return "connection://" + connection.Namespace + "/" + connection.Name
}
