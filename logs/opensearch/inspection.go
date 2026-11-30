package opensearch

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"regexp"

	inspection "github.com/flanksource/commons-db/inspect"
)

// unmappedFieldReason is how OpenSearch says a query named a field the index
// does not map: a sort or a nested clause on it.
var unmappedFieldReason = regexp.MustCompile(`(?i)no mapping found for|failed to find (nested object|field)`)

// UnmappedField reports that the request named a field the index does not map,
// which is the one failure that says the cached mapping is out of date.
func (e *OpenSearchError) UnmappedField() bool {
	if unmappedFieldReason.MatchString(e.Reason) {
		return true
	}
	for _, cause := range e.Causes {
		if unmappedFieldReason.MatchString(cause.Reason) {
			return true
		}
	}
	return false
}

// InspectionTargetPrefix starts every mapping-inspection cache key for one
// target on one connection, so a search that finds the mapping stale can drop
// all of them without knowing which index was inspected or which fields asked.
func InspectionTargetPrefix(identity, target string) string {
	return fmt.Sprintf("opensearch-target:%x/", sha256.Sum256([]byte(identity+"\x00"+target)))
}

// forgetStaleMapping drops what was inspected about index when err says the
// search named a field the index does not map, so the next run inspects again
// instead of building the same query from the same stale mapping.
func (t *Searcher) forgetStaleMapping(index string, err error) {
	var failure *OpenSearchError
	if index == "" || !errors.As(err, &failure) || !failure.UnmappedField() {
		return
	}
	inspection.Flush(inspection.FlushOptions{Prefix: InspectionTargetPrefix(t.InspectionKey(), index)})
}
