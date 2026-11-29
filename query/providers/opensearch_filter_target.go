package providers

import (
	"fmt"
	"slices"
	"strings"

	"github.com/flanksource/commons-db/logs"
	"github.com/flanksource/commons-db/logs/opensearch"
	"github.com/flanksource/commons-db/query"
)

var _ query.FilterTargetTranslator = opensearchProvider{}

// TranslateFilterTarget reverses the log line mapping a non-canonical
// OpenSearch row goes through (logs.MapFieldToLogLine, then logLineToRow): a
// few document fields become the line's message, timestamp, severity, host and
// source, @json/@input text is decoded, and every other field is flattened into
// a label keyed by its dotted path.
//
// The searcher is always built with the default mapping, so that is the one
// reversed here.
func (opensearchProvider) TranslateFilterTarget(_ query.ProviderConfig, target query.JSONPathFilterTarget) (query.TranslatedFilterTarget, error) {
	if target.Container != "" {
		return query.TranslatedFilterTarget{Target: target}, nil
	}
	return openSearchLogRowTarget(target.Field), nil
}

// openSearchLogRowTarget reverses the mapping the provider's searcher applies.
func openSearchLogRowTarget(field string) query.TranslatedFilterTarget {
	return logRowTarget(opensearch.DefaultFieldMappingConfig, field)
}

// logRowTarget is the document field a log row key was read from.
//
// A role the line always carries (message, timestamp) is exactly its one
// alias. A role written only when its alias holds a string falls back to a
// label of the role's own name, so with an alias of another name the row is
// "the alias, else that label" — no one field holds it, and an OR over both
// would also match a document whose alias disagrees with the label. Several
// aliases are read in document map order, last one wins, so no selection names
// the value the row shows either. Both are refused rather than approximated.
func logRowTarget(mapping logs.FieldMappingConfig, field string) query.TranslatedFilterTarget {
	root, _, _ := strings.Cut(field, ".")
	switch {
	case strings.HasSuffix(root, "@json") || strings.HasSuffix(root, "@input"):
		return unfilterable(fmt.Sprintf("%q is JSON text decoded after the read, which the index stores as text", root))
	case slices.Contains(mapping.Ignore, root):
		return unfilterable(fmt.Sprintf("%q is dropped by the log mapping", root))
	}
	switch field {
	case "count", "hash", "lastObserved":
		return unfilterable(fmt.Sprintf("%q is computed by the log mapping, not read from the document", field))
	case "id":
		if len(mapping.ID) > 0 {
			return unfilterable(fmt.Sprintf("the line id is read from %v when it holds a string, else the hit id", mapping.ID))
		}
		return fieldTarget("_id")
	case "message", "timestamp":
		return logRoleTarget(field, map[string][]string{"message": mapping.Message, "timestamp": mapping.Timestamp}[field], false)
	case "severity", "host", "source":
		return logRoleTarget(field, map[string][]string{"severity": mapping.Severity, "host": mapping.Host, "source": mapping.Source}[field], true)
	}
	return fieldTarget(field)
}

func logRoleTarget(role string, aliases []string, fallsBack bool) query.TranslatedFilterTarget {
	switch {
	case len(aliases) > 1:
		return unfilterable(fmt.Sprintf("%s is read from whichever of %v the document lists last", role, aliases))
	case len(aliases) == 1 && (!fallsBack || aliases[0] == role):
		return fieldTarget(aliases[0])
	case len(aliases) == 1:
		return unfilterable(fmt.Sprintf("%s is read from %q when it holds a string, else the document's own %q", role, aliases[0], role))
	case fallsBack:
		return fieldTarget(role)
	default:
		return unfilterable(fmt.Sprintf("the log mapping names no field for %s", role))
	}
}
