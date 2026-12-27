package opensearch

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"time"

	"github.com/flanksource/commons/properties"
	opensearch "github.com/opensearch-project/opensearch-go/v2"
)

const (
	// PropertyBreakerAttempts bounds how many times a request answered 429
	// (a circuit breaker or a full queue) is sent in all.
	PropertyBreakerAttempts = "opensearch.breaker.attempts"
	// PropertyBreakerBackoff is the wait before the first resend; it doubles
	// for each one after.
	PropertyBreakerBackoff = "opensearch.breaker.backoff"
)

const (
	BreakerTransient = "TRANSIENT"
	BreakerPermanent = "PERMANENT"
)

var breakerFielddata = regexp.MustCompile(`fielddata=\d+/([^,\]]+)`)

// CircuitBreakerError is a 429 circuit_breaking_exception: the cluster refused
// the request because its heap is over a breaker's limit. Nothing about the
// request was wrong. Response keeps the parsed body, so a caller classifying
// *OpenSearchError still sees it.
type CircuitBreakerError struct {
	Host       string
	Breaker    string
	Wanted     string
	Limit      string
	Fielddata  string
	Durability string
	Response   *OpenSearchError
}

func newCircuitBreakerError(host string, response *OpenSearchError) *CircuitBreakerError {
	breaker := &CircuitBreakerError{Host: host, Durability: response.Durability, Response: response}
	if match := circuitBreakerReason.FindStringSubmatch(response.Reason); match != nil {
		breaker.Breaker, breaker.Wanted, breaker.Limit = match[1], match[2], match[3]
	}
	if match := breakerFielddata.FindStringSubmatch(response.Reason); match != nil {
		breaker.Fielddata = match[1]
	}
	return breaker
}

func (e *CircuitBreakerError) Error() string {
	if e.Breaker == "" {
		return fmt.Sprintf("OpenSearch %s is out of heap: %s; retry after the cluster recovers", e.Host, e.Response.Reason)
	}
	message := fmt.Sprintf("OpenSearch %s is out of heap: %s breaker %s would exceed limit %s", e.Host, e.Breaker, e.Wanted, e.Limit)
	if e.Fielddata != "" {
		message += fmt.Sprintf(" (fielddata %s)", e.Fielddata)
	}
	return message + "; retry after the cluster recovers"
}

func (e *CircuitBreakerError) Unwrap() error { return e.Response }

// tooManyRequests reports a 429: a circuit breaker over its limit, or a full
// search/write queue. Both say the cluster was too busy, not that the request
// was wrong.
func tooManyRequests(err error) bool {
	var response *OpenSearchError
	return errors.As(err, &response) && response.StatusCode == 429 && !response.outOfContexts()
}

// RetryTooManyRequests sends a request until it is answered with something
// other than a 429, at most opensearch.breaker.attempts times (default 4)
// with a doubling opensearch.breaker.backoff (default 1s: waits 1s, 2s, 4s).
//
// A PERMANENT circuit-breaker rejection is retried too: the parent breaker
// counts real heap use, garbage the JVM has not collected yet included, and
// it reports PERMANENT whenever fielddata is part of that total. The request
// after the next collection usually goes through. Once the attempts are
// spent, the last rejection is returned, naming how many were made.
func RetryTooManyRequests[T any](ctx context.Context, send func() (T, error)) (T, error) {
	attempts := properties.Int(4, PropertyBreakerAttempts)
	if attempts < 1 {
		var zero T
		return zero, fmt.Errorf("%s must be at least 1, got %d", PropertyBreakerAttempts, attempts)
	}
	backoff := properties.Duration(time.Second, PropertyBreakerBackoff)
	for attempt := 1; ; attempt++ {
		value, err := send()
		if err == nil || !tooManyRequests(err) {
			return value, err
		}
		if attempt >= attempts {
			if attempts == 1 {
				return value, err
			}
			return value, fmt.Errorf("%w (still refused after %d attempts)", err, attempts)
		}
		select {
		case <-ctx.Done():
			return value, fmt.Errorf("%w; gave up retrying: %w", err, ctx.Err())
		case <-time.After(backoff << (attempt - 1)):
		}
	}
}

// ClientHost names the cluster a client talks to, for messages about the
// cluster itself. It is the first configured address's host.
func ClientHost(client *opensearch.Client) string {
	transport, ok := client.Transport.(interface{ URLs() []*url.URL })
	if !ok || len(transport.URLs()) == 0 {
		return "(unknown host)"
	}
	return transport.URLs()[0].Host
}
