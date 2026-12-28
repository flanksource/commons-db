package types

import (
	"errors"
	"slices"
	"strings"
	"unicode"
)

// ConnectionScheme prefixes a reference to a connection:
// connection://[<namespace or plugin type>/]<name>.
const ConnectionScheme = "connection://"

// ValidateConnectionReference refuses what cannot be the reference of a
// connection. Its error does not repeat the reference, since somebody can put a
// secret where one should be.
func ValidateConnectionReference(reference string) error {
	rest, ok := strings.CutPrefix(reference, ConnectionScheme)
	parts := strings.Split(rest, "/")
	forbidden := func(r rune) bool { return strings.ContainsRune("@?#", r) || unicode.IsSpace(r) || unicode.IsControl(r) }
	if !ok || len(parts) > 3 || slices.Contains(parts, "") || strings.ContainsFunc(rest, forbidden) {
		return errors.New("invalid connection reference: want connection://<name>, connection://<namespace>/<name> or connection://<plugin type>/<name>[/<child>], without spaces, @, ? or #")
	}
	return nil
}

// connectionString is the string form of a reference. That of an invalid one
// has no name, so that it cannot be read back, nor be taken for a literal value.
func connectionString(reference string) string {
	if ValidateConnectionReference(reference) != nil {
		return ConnectionScheme
	}
	return reference
}
