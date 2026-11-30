package opensearch

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
)

const (
	openSearchErrorBodyLimit = 64 << 10
	openSearchReasonLimit    = 2048
)

type OpenSearchErrorCause struct {
	Type   string
	Reason string
}

// OpenSearchError is a bounded summary of a non-success OpenSearch response.
type OpenSearchError struct {
	Operation     string
	StatusCode    int
	Status        string
	Type          string
	Reason        string
	Causes        []OpenSearchErrorCause
	BodyTruncated bool
	// Durability is the circuit breaker's TRANSIENT or PERMANENT, when the
	// response was a circuit_breaking_exception.
	Durability string
}

func (e *OpenSearchError) Error() string {
	message := fmt.Sprintf("opensearch: %s failed with status %s", e.Operation, e.Status)
	if e.Type != "" || e.Reason != "" {
		message += ": " + formatOpenSearchCause(OpenSearchErrorCause{Type: e.Type, Reason: e.Reason})
	}
	for _, cause := range e.Causes {
		message += "; caused by " + formatOpenSearchCause(cause)
	}
	if e.BodyTruncated {
		message += " [response truncated]"
	}
	return message
}

type openSearchErrorCausePayload struct {
	Type     string                       `json:"type"`
	Reason   string                       `json:"reason"`
	CausedBy *openSearchErrorCausePayload `json:"caused_by"`
	// Durability is set on a circuit_breaking_exception: TRANSIENT when the
	// memory is expected to free up on its own, PERMANENT when it is not.
	Durability string `json:"durability"`
}

type openSearchErrorEnvelope struct {
	Error struct {
		openSearchErrorCausePayload
		RootCauses   []openSearchErrorCausePayload `json:"root_cause"`
		FailedShards []struct {
			Reason openSearchErrorCausePayload `json:"reason"`
		} `json:"failed_shards"`
	} `json:"error"`
	Status int `json:"status"`
}

// ErrorResponse is a non-success OpenSearch response to summarise.
type ErrorResponse struct {
	Operation string
	// Host names the cluster in a circuit-breaker error, which is about the
	// cluster rather than the request.
	Host       string
	StatusCode int
	Status     string
	Body       io.Reader
}

// ReadError summarises a non-success OpenSearch response: an *OpenSearchError,
// or a *CircuitBreakerError wrapping one when the cluster refused the request
// with a 429 for lack of heap.
func ReadError(response ErrorResponse) error {
	data, err := io.ReadAll(io.LimitReader(response.Body, openSearchErrorBodyLimit+1))
	if err != nil {
		return fmt.Errorf("read OpenSearch %s error response: %w", response.Operation, err)
	}
	truncated := len(data) > openSearchErrorBodyLimit
	if truncated {
		data = data[:openSearchErrorBodyLimit]
	}
	parsed := &OpenSearchError{
		Operation: response.Operation, StatusCode: response.StatusCode, Status: response.Status, BodyTruncated: truncated,
	}
	envelope, ok := decodeOpenSearchErrorEnvelope(data)
	if !ok {
		parsed.Type = "invalid_error_response"
		parsed.Reason = truncateOpenSearchReason(strings.TrimSpace(string(data)))
		return parsed
	}
	if envelope.Status != 0 {
		parsed.StatusCode = envelope.Status
	}
	primary := primaryOpenSearchCause(envelope)
	parsed.Type = primary.Type
	parsed.Reason = truncateOpenSearchReason(primary.Reason)
	parsed.Durability = primary.Durability
	seen := map[string]bool{primary.Type + "\x00" + primary.Reason: true}
	for cause := primary.CausedBy; cause != nil; cause = cause.CausedBy {
		key := cause.Type + "\x00" + cause.Reason
		if seen[key] {
			continue
		}
		seen[key] = true
		parsed.Causes = append(parsed.Causes, OpenSearchErrorCause{
			Type: cause.Type, Reason: truncateOpenSearchReason(cause.Reason),
		})
	}
	if parsed.StatusCode == http.StatusTooManyRequests && parsed.Type == OpenSearchCircuitBreakerType {
		return newCircuitBreakerError(response.Host, parsed)
	}
	return parsed
}

// decodeOpenSearchErrorEnvelope reads the error envelope, including from a body
// cut at the read limit. A rejection that trips on many shards repeats its root
// cause once per shard and overruns the limit, so the prefix is walked value by
// value and keeps every member that decoded whole before the cut. ok is false
// only when no error member could be read at all — a body that is not JSON.
func decodeOpenSearchErrorEnvelope(data []byte) (openSearchErrorEnvelope, bool) {
	var envelope openSearchErrorEnvelope
	if err := json.Unmarshal(data, &envelope); err == nil {
		return envelope, true
	}
	envelope = openSearchErrorEnvelope{}
	decoder := json.NewDecoder(bytes.NewReader(data))
	_ = decodeJSONObject(decoder, func(key string) error {
		switch key {
		case "error":
			return decodeOpenSearchErrorBody(decoder, &envelope)
		case "status":
			return decoder.Decode(&envelope.Status)
		default:
			return skipJSONValue(decoder)
		}
	})
	found := envelope.Error.Type != "" || envelope.Error.Reason != "" ||
		len(envelope.Error.RootCauses) > 0 || envelope.Error.CausedBy != nil || len(envelope.Error.FailedShards) > 0
	return envelope, found
}

func decodeOpenSearchErrorBody(decoder *json.Decoder, envelope *openSearchErrorEnvelope) error {
	body := &envelope.Error
	return decodeJSONObject(decoder, func(key string) error {
		switch key {
		case "type":
			return decoder.Decode(&body.Type)
		case "reason":
			return decoder.Decode(&body.Reason)
		case "durability":
			return decoder.Decode(&body.Durability)
		case "caused_by":
			return decoder.Decode(&body.CausedBy)
		case "root_cause":
			return decodeJSONArray(decoder, func() error {
				var cause openSearchErrorCausePayload
				if err := decoder.Decode(&cause); err != nil {
					return err
				}
				body.RootCauses = append(body.RootCauses, cause)
				return nil
			})
		case "failed_shards":
			return decodeJSONArray(decoder, func() error {
				var shard struct {
					Reason openSearchErrorCausePayload `json:"reason"`
				}
				if err := decoder.Decode(&shard); err != nil {
					return err
				}
				body.FailedShards = append(body.FailedShards, shard)
				return nil
			})
		default:
			return skipJSONValue(decoder)
		}
	})
}

// decodeJSONObject walks one object, handing each key to member, which must
// consume its value. It stops at the first value that does not decode.
func decodeJSONObject(decoder *json.Decoder, member func(key string) error) error {
	if err := expectJSONDelim(decoder, '{'); err != nil {
		return err
	}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		key, ok := token.(string)
		if !ok {
			return fmt.Errorf("object key is %T, not a string", token)
		}
		if err := member(key); err != nil {
			return err
		}
	}
	_, err := decoder.Token()
	return err
}

func decodeJSONArray(decoder *json.Decoder, element func() error) error {
	if err := expectJSONDelim(decoder, '['); err != nil {
		return err
	}
	for decoder.More() {
		if err := element(); err != nil {
			return err
		}
	}
	_, err := decoder.Token()
	return err
}

func expectJSONDelim(decoder *json.Decoder, want json.Delim) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	if delim, ok := token.(json.Delim); !ok || delim != want {
		return fmt.Errorf("expected %q, got %v", want, token)
	}
	return nil
}

func skipJSONValue(decoder *json.Decoder) error {
	var skipped json.RawMessage
	return decoder.Decode(&skipped)
}

func primaryOpenSearchCause(envelope openSearchErrorEnvelope) openSearchErrorCausePayload {
	if len(envelope.Error.RootCauses) > 0 {
		primary := envelope.Error.RootCauses[0]
		for _, shard := range envelope.Error.FailedShards {
			if shard.Reason.Type == primary.Type && shard.Reason.Reason == primary.Reason {
				return shard.Reason
			}
		}
		return primary
	}
	if envelope.Error.CausedBy != nil {
		return *envelope.Error.CausedBy
	}
	if len(envelope.Error.FailedShards) > 0 {
		return envelope.Error.FailedShards[0].Reason
	}
	return envelope.Error.openSearchErrorCausePayload
}

// circuitBreakerReason reads the breaker and the two sizes out of a
// circuit_breaking_exception reason, e.g. "[parent] Data too large, data for
// [<reused_arrays>] would be [1020537376/973.2mb], which is larger than the limit
// of [1020054732/972.7mb], ...".
var circuitBreakerReason = regexp.MustCompile(`^\[([^\]]+)\] Data too large, .*? would be \[\d+/([^\]]+)\], which is larger than the limit of \[\d+/([^\]]+)\]`)

// OpenSearchCircuitBreakerType is the error type OpenSearch rejects a request
// with when answering it would exceed the memory a circuit breaker allows.
const OpenSearchCircuitBreakerType = "circuit_breaking_exception"

// CircuitBreaker reports that the cluster refused the request for lack of
// memory: nothing about the request was wrong, and a narrower or later one can
// succeed.
func (e *OpenSearchError) CircuitBreaker() bool {
	if e.Type == OpenSearchCircuitBreakerType {
		return true
	}
	for _, cause := range e.Causes {
		if cause.Type == OpenSearchCircuitBreakerType {
			return true
		}
	}
	return false
}

func formatOpenSearchCause(cause OpenSearchErrorCause) string {
	if cause.Type == OpenSearchCircuitBreakerType {
		if match := circuitBreakerReason.FindStringSubmatch(cause.Reason); match != nil {
			return fmt.Sprintf("the cluster's [%s] memory circuit breaker refused the request, which would have needed %s against a %s limit; "+
				"narrow the time range or filters, or retry once the cluster has memory to spare", match[1], match[2], match[3])
		}
	}
	if cause.Type == "" {
		return cause.Reason
	}
	if cause.Reason == "" {
		return cause.Type
	}
	return cause.Type + ": " + cause.Reason
}

func truncateOpenSearchReason(reason string) string {
	runes := []rune(reason)
	if len(runes) <= openSearchReasonLimit {
		return reason
	}
	return string(runes[:openSearchReasonLimit]) + "... [truncated]"
}
