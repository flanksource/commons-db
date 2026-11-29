package profiles

import (
	"errors"
	"net/http"

	"github.com/flanksource/clicky/entity"
	"github.com/flanksource/commons-db/logs/opensearch"
)

// backendStatusError classifies a failure a profile's backend answered with,
// for the reads clicky's transport writes — a profile's rows and its filter
// lookups. Unclassified, the transport reports it as an opaque internal error,
// which hides a cluster that ran out of memory behind "the server broke".
//
// The message is the error's own text: an OpenSearchError is already a bounded
// summary with no stack trace or credentials in it. Anything else is returned
// unchanged, to be classified, or kept opaque, by whoever knows what it is.
func backendStatusError(err error) error {
	var failure *opensearch.OpenSearchError
	if !errors.As(err, &failure) {
		return err
	}
	switch {
	case failure.CircuitBreaker() || failure.StatusCode == http.StatusTooManyRequests || failure.StatusCode == http.StatusServiceUnavailable:
		return entity.NewStatusError(http.StatusServiceUnavailable, "backend_unavailable", err.Error())
	case failure.StatusCode >= http.StatusBadRequest && failure.StatusCode < http.StatusInternalServerError:
		return entity.NewStatusError(http.StatusUnprocessableEntity, "query_rejected", err.Error())
	default:
		return entity.NewStatusError(http.StatusBadGateway, "backend_error", err.Error())
	}
}
