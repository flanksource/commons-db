package opensearch

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	dutyContext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/logs"
	"github.com/flanksource/commons-db/types"
)

func TestInspectionKeyDoesNotExposeUnkeyedCredentialDigest(t *testing.T) {
	const address = "https://reader:example@example.test"
	searcher := &Searcher{config: &Backend{Address: address}}
	unkeyed := fmt.Sprintf("opensearch:%x", sha256.Sum256([]byte(address)))

	key := searcher.InspectionKey()
	if key == unkeyed {
		t.Fatal("inspection key must not be an unkeyed digest of a credential-bearing address")
	}
	if key != searcher.InspectionKey() {
		t.Fatal("inspection key must remain stable for the process lifetime")
	}
}

func TestSearchRawSummarizesOpenSearchErrorsWithoutRemoteStackTraces(t *testing.T) {
	var requestedErrorTrace string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		requestedErrorTrace = r.URL.Query().Get("error_trace")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprint(w, `{"error":{"root_cause":[{"type":"parse_exception","reason":"failed to parse date field [2026-08-14T00:00:00Z] with format [epoch_millis]","stack_trace":"OpenSearchParseException\n\tat org.opensearch.security.transport.SecurityRequestHandler.messageReceivedDecorate(SecurityRequestHandler.java:217)"}],"type":"search_phase_execution_exception","reason":"all shards failed","failed_shards":[{"reason":{"type":"parse_exception","reason":"failed to parse date field [2026-08-14T00:00:00Z] with format [epoch_millis]","caused_by":{"type":"illegal_argument_exception","reason":"failed to parse date field [2026-08-14T00:00:00Z] with format [epoch_millis]"}}}]},"status":400}`)
	}))
	defer server.Close()

	ctx := dutyContext.New()
	searcher, err := New(ctx, Backend{Address: server.URL}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = searcher.SearchRaw(ctx, Request{Index: "logs", Query: `{"query":{"match_all":{}}}`, Limit: "10"})
	if err == nil {
		t.Fatal("expected the rejected search to fail")
	}
	if requestedErrorTrace != "" {
		t.Fatalf("error_trace = %q, want no remote stack trace", requestedErrorTrace)
	}
	message := err.Error()
	for _, unwanted := range []string{"stack_trace", "SecurityRequestHandler", `"root_cause"`} {
		if strings.Contains(message, unwanted) {
			t.Fatalf("error contains %q: %s", unwanted, message)
		}
	}
	if !strings.Contains(message, "parse_exception: failed to parse date field [2026-08-14T00:00:00Z] with format [epoch_millis]") {
		t.Fatalf("error lost the root cause: %s", message)
	}
	var openSearchError *OpenSearchError
	if !errors.As(err, &openSearchError) || openSearchError.StatusCode != http.StatusBadRequest {
		t.Fatalf("error = %#v, want typed OpenSearch status 400", err)
	}
}

func TestSearchRawBoundsMalformedOpenSearchErrorBodies(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusBadGateway)
		_, _ = fmt.Fprint(w, strings.Repeat("x", openSearchErrorBodyLimit+1024))
	}))
	defer server.Close()

	ctx := dutyContext.New()
	searcher, err := New(ctx, Backend{Address: server.URL}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = searcher.SearchRaw(ctx, Request{Index: "logs", Query: `{"query":{"match_all":{}}}`, Limit: "10"})
	var openSearchError *OpenSearchError
	if !errors.As(err, &openSearchError) || !openSearchError.BodyTruncated {
		t.Fatalf("error = %#v, want a typed truncated OpenSearch error", err)
	}
	if len(err.Error()) > openSearchReasonLimit+256 || !strings.Contains(err.Error(), "[response truncated]") {
		t.Fatalf("error is not explicitly bounded: %s", err)
	}
}

func TestSearchRawPreservesNativeEnvelope(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{
          "took": 7,
          "timed_out": false,
          "hits": {"total":{"value":1,"relation":"eq"},"max_score":1,"hits":[
            {"_index":"logs","_id":"one","_score":1,"_source":{"message":"hello","custom":42}}
          ]},
          "aggregations":{"levels":{"buckets":[{"key":"info","doc_count":1}]}}
        }`)
	}))
	defer server.Close()

	ctx := dutyContext.New()
	searcher, err := New(ctx, Backend{Address: server.URL}, nil)
	if err != nil {
		t.Fatal(err)
	}
	result, err := searcher.SearchRaw(ctx, Request{Index: "logs", Query: `{"query":{"match_all":{}}}`, Limit: "10"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Took != 7 || result.Hits.Total.Value != 1 || result.Hits.Hits[0].Source["custom"] != int64(42) {
		t.Fatalf("raw response lost native fields: %#v", result)
	}
	if result.Aggregations["levels"] == nil {
		t.Fatalf("raw response lost aggregations: %#v", result.Aggregations)
	}
}

func TestNewHonorsInsecureTLS(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		username, password, ok := r.BasicAuth()
		if !ok || username != "reader" || password != "secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"took":0,"timed_out":false,"hits":{"total":{"value":0,"relation":"eq"},"hits":[]}}`)
	}))
	defer server.Close()

	ctx := dutyContext.New()
	credentials := Backend{
		Address: server.URL, Username: &types.EnvVar{ValueStatic: "reader"},
		Password: &types.EnvVar{ValueStatic: "secret"},
	}
	request := Request{Index: "logs", Query: `{"query":{"match_all":{}}}`, Limit: "10"}
	verifying, err := New(ctx, credentials, nil)
	if err != nil {
		t.Fatalf("create the verifying client: %v", err)
	}
	if _, err := verifying.SearchRaw(ctx, request); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("self-signed TLS must fail without explicit insecure TLS, got %v", err)
	}
	credentials.InsecureTLS = true
	searcher, err := New(ctx, credentials, nil)
	if err != nil {
		t.Fatalf("insecure TLS connection failed: %v", err)
	}
	if _, err := searcher.SearchRaw(ctx, request); err != nil {
		t.Fatalf("search over insecure TLS failed: %v", err)
	}
}

var preprocessJSONFieldsCases = []struct {
	name     string
	input    map[string]any
	expected map[string]any
}{
	{
		name: "valid JSON in @json field",
		input: map[string]any{
			"message":     "test message",
			"config@json": `{"key": "value", "number": 42}`,
			"other_field": "normal value",
		},
		expected: map[string]any{
			"message":     "test message",
			"config@json": map[string]any{"key": "value", "number": float64(42)},
			"other_field": "normal value",
		},
	},
	{
		name: "invalid JSON in @json field - should remain unchanged",
		input: map[string]any{
			"message":     "test message",
			"config@json": `{"key": "value", invalid json}`,
			"other_field": "normal value",
		},
		expected: map[string]any{
			"message":     "test message",
			"config@json": `{"key": "value", invalid json}`,
			"other_field": "normal value",
		},
	},
	{
		name: "non-string value in @json field - should remain unchanged",
		input: map[string]any{
			"message":     "test message",
			"config@json": 42,
			"other_field": "normal value",
		},
		expected: map[string]any{
			"message":     "test message",
			"config@json": 42,
			"other_field": "normal value",
		},
	},
	{
		name: "nested JSON objects",
		input: map[string]any{
			"complex@json": `{"nested": {"deep": {"value": "test"}}, "array": [1, 2, 3]}`,
		},
		expected: map[string]any{
			"complex@json": map[string]any{
				"nested": map[string]any{
					"deep": map[string]any{
						"value": "test",
					},
				},
				"array": []any{float64(1), float64(2), float64(3)},
			},
		},
	},
	{
		name: "empty JSON object",
		input: map[string]any{
			"empty@json": `{}`,
		},
		expected: map[string]any{
			"empty@json": map[string]any{},
		},
	},
	{
		name: "empty JSON array",
		input: map[string]any{
			"empty@json": `[]`,
		},
		expected: map[string]any{
			"empty@json": []any{},
		},
	},
	{
		name: "fields without @json or @input suffix - should remain unchanged",
		input: map[string]any{
			"message":     "test message",
			"config":      `{"key": "value"}`,
			"other_field": "normal value",
		},
		expected: map[string]any{
			"message":     "test message",
			"config":      `{"key": "value"}`,
			"other_field": "normal value",
		},
	},
	{
		name: "mixed valid and invalid JSON fields",
		input: map[string]any{
			"valid@json":   `{"valid": true}`,
			"invalid@json": `{invalid json}`,
		},
		expected: map[string]any{
			"valid@json":   map[string]any{"valid": true},
			"invalid@json": `{invalid json}`,
		},
	},
}

func TestPreprocessJSONFields(t *testing.T) {
	for _, tt := range preprocessJSONFieldsCases {
		t.Run(tt.name, func(t *testing.T) {
			// Make a copy of input to avoid modifying the test case
			input := make(map[string]any)
			for k, v := range tt.input {
				input[k] = v
			}

			preprocessJSONFields(input)

			if !reflect.DeepEqual(input, tt.expected) {
				t.Errorf("preprocessJSONFields() got = %v, want %v", input, tt.expected)
			}
		})
	}
}

func TestPreprocessJSONFieldsModifiesInPlace(t *testing.T) {
	original := map[string]any{
		"config@json": `{"modified": true}`,
		"unchanged":   "value",
	}

	preprocessJSONFields(original)

	// Verify the original map was modified
	configValue, ok := original["config@json"].(map[string]any)
	if !ok {
		t.Errorf("Expected config@json to be unmarshalled to map[string]any, got %T", original["config@json"])
		return
	}

	if configValue["modified"] != true {
		t.Errorf("Expected config@json.modified to be true, got %v", configValue["modified"])
	}

	// Verify unchanged field remains the same
	if original["unchanged"] != "value" {
		t.Errorf("Expected unchanged field to remain 'value', got %v", original["unchanged"])
	}
}

func TestParseSearchResponseWithJSONFields(t *testing.T) {
	searcher := &Searcher{
		mappingConfig: &logs.FieldMappingConfig{
			Message: []string{"message"},
		},
	}

	response := Response{
		Hits: HitsInfo{
			Hits: []SearchHit{
				{
					ID: "test-id-1",
					Source: map[string]any{
						"message":        "Test log message",
						"config@json":    `{"environment": "test", "debug": true, "port": 8080}`,
						"metadata@input": `{"user": {"id": 123, "name": "alice"}, "tags": ["important", "urgent"]}`,
						"normal_field":   "regular value",
					},
				},
			},
		},
	}

	ctx := dutyContext.New()
	result := searcher.parseSearchResponse(ctx, response)

	if len(result.Logs) != 1 {
		t.Fatalf("Expected 1 log entry, got %d", len(result.Logs))
	}

	logEntry := result.Logs[0]

	// Verify message was extracted
	if logEntry.Message != "Test log message" {
		t.Errorf("Expected message 'Test log message', got '%s'", logEntry.Message)
	}

	// Verify ID was set
	if logEntry.ID != "test-id-1" {
		t.Errorf("Expected ID 'test-id-1', got '%s'", logEntry.ID)
	}

	// Check that JSON fields were processed and flattened into labels
	expectedLabels := map[string]string{
		// From config@json
		"config@json.environment": "test",
		"config@json.debug":       "true",
		"config@json.port":        "8080",
		// Normal field
		"normal_field": "regular value",
	}

	for expectedKey, expectedValue := range expectedLabels {
		if actualValue, exists := logEntry.Labels[expectedKey]; !exists {
			t.Errorf("Expected label '%s' to exist", expectedKey)
		} else if actualValue != expectedValue {
			t.Errorf("Expected label '%s' to have value '%s', got '%s'", expectedKey, expectedValue, actualValue)
		}
	}
}

func TestParseSearchResponseWithAggregations(t *testing.T) {
	searcher := &Searcher{}

	aggs := map[string]any{
		"operations": map[string]any{
			"doc_count_error_upper_bound": float64(0),
			"sum_other_doc_count":         float64(0),
			"buckets": []any{
				map[string]any{"key": "asfile.SCO", "doc_count": float64(42)},
				map[string]any{"key": "asfile.VPM", "doc_count": float64(17)},
			},
		},
	}

	response := Response{
		Hits: HitsInfo{
			Hits: []SearchHit{
				{ID: "hit-1", Source: map[string]any{"message": "first"}},
			},
		},
		Aggregations: aggs,
	}

	ctx := dutyContext.New()
	result := searcher.parseSearchResponse(ctx, response)

	if result.Metadata == nil {
		t.Fatal("expected Metadata to be populated with aggregations, got nil")
	}

	got, ok := result.Metadata["aggregations"]
	if !ok {
		t.Fatal("expected Metadata[\"aggregations\"] to be set")
	}

	if !reflect.DeepEqual(got, aggs) {
		t.Errorf("aggregation round-trip mismatch:\nwant: %#v\ngot:  %#v", aggs, got)
	}

	if len(result.Logs) != 1 || result.Logs[0].ID != "hit-1" {
		t.Errorf("expected aggregation handling not to disturb hits parsing, got %+v", result.Logs)
	}
}

func TestParseSearchResponseWithoutAggregations(t *testing.T) {
	searcher := &Searcher{}

	response := Response{
		Hits: HitsInfo{
			Hits: []SearchHit{
				{ID: "hit-1", Source: map[string]any{"message": "first"}},
			},
		},
	}

	ctx := dutyContext.New()
	result := searcher.parseSearchResponse(ctx, response)

	if result.Metadata != nil {
		if _, ok := result.Metadata["aggregations"]; ok {
			t.Errorf("expected no aggregations metadata when response has none, got %v", result.Metadata)
		}
	}
}
