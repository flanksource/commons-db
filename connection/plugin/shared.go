package plugin

import (
	"slices"
	"strings"

	"github.com/flanksource/commons-db/plugin"
	"github.com/flanksource/commons-db/query/schema"
)

const (
	// DirVariable lists the directories searched before $PATH.
	DirVariable = "CONNECTION_PLUGINS_DIR"
	prefix      = "connection-"
)

var family = plugin.Family{Prefix: prefix, DirVariable: DirVariable, Problem: clash}

type (
	SearchPath = plugin.SearchPath
	Binary     = plugin.Binary
	Reason     = plugin.Reason
	Error      = plugin.Error
)

const (
	ReasonNotFound         = plugin.ReasonNotFound
	ReasonAuthRequired     = plugin.ReasonAuthRequired
	ReasonApprovalRequired = plugin.ReasonApprovalRequired
	ReasonDenied           = plugin.ReasonDenied
	ReasonUnavailable      = plugin.ReasonUnavailable
	ReasonUnsupported      = plugin.ReasonUnsupported
)

// DefaultSearchPath is this process's own CONNECTION_PLUGINS_DIR and $PATH.
func DefaultSearchPath() SearchPath { return family.SearchPath() }

// Discover finds the connection-<type> executables in search, by type.
func Discover(search SearchPath) []Binary { return family.Discover(search) }

// Refuse is an Error of reason.
func Refuse(reason Reason, format string, args ...any) *Error {
	return plugin.Refuse(reason, format, args...)
}

// ReasonOf is why a plugin refused; "" for any other error.
func ReasonOf(err error) Reason { return plugin.ReasonOf(err) }

func clash(typ string) string {
	if builtIn := strings.ReplaceAll(typ, "-", "_"); slices.Contains(schema.ConnectionTypes(), builtIn) {
		return "connection type " + builtIn + " is built in, and a plugin cannot replace it"
	}
	return ""
}
