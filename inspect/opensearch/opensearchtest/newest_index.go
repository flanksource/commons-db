// Package opensearchtest fakes what mapping inspection asks an OpenSearch
// cluster before it reads a mapping, for tests whose fake cluster answers the
// mapping and search requests themselves.
package opensearchtest

import (
	"fmt"
	"net/http"
	"strings"
)

// NewestIndexSuffix stands in for a target's wildcard in the index
// ServeNewestIndex reports, so `logs-*` is answered as `logs-000001`.
const NewestIndexSuffix = "000001"

// ServeNewestIndex answers `_cat/indices/<target>` — how inspection finds the
// one index whose mapping it reads — with a single index: the target's first
// name with its wildcard replaced by NewestIndexSuffix. It reports whether it
// answered, so a fake handler calls it first and returns when it did.
func ServeNewestIndex(w http.ResponseWriter, r *http.Request) bool {
	target, ok := strings.CutPrefix(r.URL.Path, "/_cat/indices/")
	if !ok {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	name := strings.ReplaceAll(strings.Split(target, ",")[0], "*", NewestIndexSuffix)
	_, _ = fmt.Fprintf(w, `[{"index":%q,"creation.date":"1"}]`, name)
	return true
}
