package opensearch

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// circuitBreakerCause is one root cause of a parent circuit-breaker rejection,
// as OpenSearch reports it once per shard that tripped.
const circuitBreakerCause = `{"type":"circuit_breaking_exception","reason":"[parent] Data too large, data for [<reused_arrays>] would be [1020537376/973.2mb], which is larger than the limit of [1020054732/972.7mb], real usage: [1020537304/973.2mb], new bytes reserved: [72/72b], usages [request=723600/706.6kb, fielddata=385731209/367.8mb, in_flight_requests=778/778b, neural_search=0/0b]","bytes_wanted":1020537376,"bytes_limit":1020054732,"durability":"PERMANENT"}`

// oversizedCircuitBreakerBody repeats the cause until the body overruns the
// read limit, so the parser only ever sees a prefix cut mid-array.
func oversizedCircuitBreakerBody() string {
	causes := strings.Repeat(circuitBreakerCause+",", openSearchErrorBodyLimit/len(circuitBreakerCause)+8)
	return `{"error":{"root_cause":[` + causes + circuitBreakerCause + `],"type":"search_phase_execution_exception","reason":"all shards failed"},"status":429}`
}

func TestReadOpenSearchErrorParsesABodyCutAtTheReadLimit(t *testing.T) {
	body := oversizedCircuitBreakerBody()
	if len(body) <= openSearchErrorBodyLimit {
		t.Fatalf("fixture is %d bytes, want more than the %d byte read limit", len(body), openSearchErrorBodyLimit)
	}
	err := ReadError(ErrorResponse{Operation: "search", StatusCode: http.StatusInternalServerError, Status: "500 Internal Server Error", Body: strings.NewReader(body)})

	parsed, ok := err.(*OpenSearchError)
	if !ok {
		t.Fatalf("error = %#v, want *OpenSearchError", err)
	}
	got := fmt.Sprintf("%s|%v|%d", parsed.Type, parsed.BodyTruncated, parsed.StatusCode)
	if want := "circuit_breaking_exception|true|500"; got != want {
		t.Fatalf("parsed type|truncated|status = %s, want %s", got, want)
	}
}

func TestOpenSearchErrorExplainsACircuitBreakerRejection(t *testing.T) {
	err := ReadError(ErrorResponse{Operation: "search", StatusCode: http.StatusInternalServerError, Status: "500 Internal Server Error", Body: strings.NewReader(oversizedCircuitBreakerBody())})

	want := "opensearch: search failed with status 500 Internal Server Error: " +
		"the cluster's [parent] memory circuit breaker refused the request, which would have needed 973.2mb against a 972.7mb limit; " +
		"narrow the time range or filters, or retry once the cluster has memory to spare [response truncated]"
	if err.Error() != want {
		t.Fatalf("message =\n%s\nwant\n%s", err.Error(), want)
	}
}

// The raw body is only ever a last resort for a response that is not JSON at
// all — a proxy's HTML page, say — and stays bounded.
func TestReadOpenSearchErrorKeepsANonJSONBodyAsItsReason(t *testing.T) {
	err := ReadError(ErrorResponse{Operation: "search", StatusCode: http.StatusBadGateway, Status: "502 Bad Gateway", Body: strings.NewReader("<html>bad gateway</html>")})
	if want := "opensearch: search failed with status 502 Bad Gateway: invalid_error_response: <html>bad gateway</html>"; err.Error() != want {
		t.Fatalf("message = %s, want %s", err.Error(), want)
	}
}
