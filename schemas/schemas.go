// Package schemas serves the JSON schemas commons-db documents its authored
// formats with, so another tool's schema can reference the same definitions
// the query UI's editors read rather than restating them.
package schemas

import _ "embed"

//go:embed profile.json
var profile []byte

// Profile is the JSON schema (draft 2020-12) of a query profile document.
func Profile() []byte { return profile }
