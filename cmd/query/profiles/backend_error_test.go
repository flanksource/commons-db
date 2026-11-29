package profiles

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/flanksource/clicky/entity"
	"github.com/flanksource/commons-db/logs/opensearch"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// clicky's transport answers an unclassified error as an opaque "internal
// server error", so a backend's refusal has to be classified here or the person
// looking at the profile never learns the cluster was out of memory.
var _ = Describe("backendStatusError", func() {
	DescribeTable("classifies an OpenSearch failure by whose it is to fix",
		func(failure *opensearch.OpenSearchError, status int, code string) {
			wrapped := fmt.Errorf("execute profile %q: %w", "otel", failure)

			var classified *entity.StatusError
			Expect(errors.As(backendStatusError(wrapped), &classified)).To(BeTrue())
			Expect([]any{classified.Status, classified.Code, classified.Message}).To(Equal(
				[]any{status, code, wrapped.Error()}))
		},
		Entry("a circuit breaker is the cluster's to recover from",
			&opensearch.OpenSearchError{Operation: "search", StatusCode: http.StatusInternalServerError, Status: "500 Internal Server Error",
				Type: opensearch.OpenSearchCircuitBreakerType, Reason: "[parent] Data too large"},
			http.StatusServiceUnavailable, "backend_unavailable"),
		Entry("too many requests is the cluster's to recover from",
			&opensearch.OpenSearchError{Operation: "search", StatusCode: http.StatusTooManyRequests, Status: "429 Too Many Requests",
				Type: "es_rejected_execution_exception"},
			http.StatusServiceUnavailable, "backend_unavailable"),
		Entry("a rejected query is the profile's to change",
			&opensearch.OpenSearchError{Operation: "search", StatusCode: http.StatusBadRequest, Status: "400 Bad Request",
				Type: "parse_exception", Reason: "failed to parse date field"},
			http.StatusUnprocessableEntity, "query_rejected"),
		Entry("any other failure is the backend's",
			&opensearch.OpenSearchError{Operation: "search", StatusCode: http.StatusInternalServerError, Status: "500 Internal Server Error",
				Type: "null_pointer_exception"},
			http.StatusBadGateway, "backend_error"),
	)

	It("leaves an error that is not a backend's failure as it was", func() {
		failure := errors.New("profile store is down")
		Expect(backendStatusError(failure)).To(BeIdenticalTo(failure))
	})
})
