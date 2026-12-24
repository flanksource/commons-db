package plugin

import (
	"slices"
	"strings"
)

const scheme = "connection://"

// Reference is connection://<type>/<name>[/<child>].
type Reference struct {
	Type, Name, Child string
}

// ParseReference reads a reference; false for any other form, including
// connection://<name>.
func ParseReference(reference string) (Reference, bool) {
	rest, ok := strings.CutPrefix(reference, scheme)
	parts := strings.Split(rest, "/")
	if !ok || len(parts) < 2 || len(parts) > 3 || slices.Contains(parts, "") {
		return Reference{}, false
	}
	parsed := Reference{Type: parts[0], Name: parts[1]}
	if len(parts) == 3 {
		parsed.Child = parts[2]
	}
	return parsed, true
}

// path is the reference beneath its type: <name>[/<child>].
func (r Reference) path() string {
	if r.Child == "" {
		return r.Name
	}
	return r.Name + "/" + r.Child
}

func (r Reference) String() string { return scheme + r.Type + "/" + r.path() }
