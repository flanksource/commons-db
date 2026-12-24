package connections

import (
	"context"
	"slices"
	"strings"

	"github.com/flanksource/commons-db/connection/plugin"
	"github.com/flanksource/commons-db/models"
	"github.com/google/uuid"
)

// withPlugins adds the connections of the plugins whose types options lists; a
// plugin of another type is not started. One that fails is listed as a single
// connection carrying the reason, so it hides nothing else.
func (s *Service) withPlugins(listed []*models.Connection, options ListOptions) []*models.Connection {
	requested := connectionTypeFilter(options)
	for _, typ := range s.plugins.Types() {
		if len(requested) > 0 && !slices.Contains(requested, typ) {
			continue
		}
		listed = append(listed, s.pluginConnections(typ)...)
	}
	slices.SortStableFunc(listed, func(a, b *models.Connection) int { return strings.Compare(a.Name, b.Name) })
	return listed
}

func (s *Service) pluginConnections(typ string) []*models.Connection {
	entries, err := s.plugins.List(s.context(), typ, plugin.ListRequest{})
	var connections []*models.Connection
	for _, entry := range entries {
		var connection *models.Connection
		if connection, err = entry.Model(); err != nil {
			break
		}
		connections = append(connections, connection)
	}
	if err != nil {
		return []*models.Connection{{Name: typ, Type: typ, Virtual: true, ReadOnly: true, Warnings: []string{err.Error()}}}
	}
	return connections
}

// pluginConnection is the connection a plugin reference names, nil for any
// other id.
func (s *Service) pluginConnection(id string) (*models.Connection, error) {
	reference, ok := s.plugins.Owns(id)
	if !ok {
		return nil, nil
	}
	answered, err := resolveVirtualConnection(s.context(), s.virtual, id)
	if err != nil {
		return nil, err
	}
	db, err := s.optionalStore()
	if err != nil {
		return nil, err
	}
	if err := s.plugins.Conflict(db, answered, reference); err != nil {
		return nil, err
	}
	return s.plugins.Resolve(s.context(), reference)
}

// pluginConnectionByID is the plugin connection a list gave id to, nil when
// there is none. Only asking every plugin can tell, so what is stored is looked
// for first.
func (s *Service) pluginConnectionByID(id string) (*models.Connection, error) {
	if _, err := uuid.Parse(id); err != nil {
		return nil, nil
	}
	for _, typ := range s.plugins.Types() {
		for _, connection := range s.pluginConnections(typ) {
			if reference, ok := plugin.ReferenceOf(connection); ok && connection.ID.String() == strings.ToLower(id) {
				return s.plugins.Resolve(s.context(), reference)
			}
		}
	}
	return nil, nil
}

// Plugin is a program that adds a connection type.
type Plugin struct {
	Type    string `json:"type"`
	Path    string `json:"path"`
	Version string `json:"version,omitempty"`
	Label   string `json:"label,omitempty"`
	// Hidden are other programs for the same type, later in the search path.
	Hidden []string `json:"hidden,omitempty"`
	// Problem is why the plugin cannot be used.
	Problem string `json:"problem,omitempty"`
}

// ListPlugins describes registry's plugins, starting each to ask its version.
func ListPlugins(ctx context.Context, registry *plugin.Registry) []Plugin {
	plugins := []Plugin{}
	for _, binary := range registry.Binaries() {
		listed := Plugin{Type: binary.Type, Path: binary.Path, Hidden: binary.Hidden, Problem: binary.Problem}
		if listed.Problem == "" {
			info, err := registry.Info(ctx, binary.Type)
			if err != nil {
				listed.Problem = err.Error()
			}
			listed.Version, listed.Label = info.Version, info.Label
		}
		plugins = append(plugins, listed)
	}
	return plugins
}
