package providers

import (
	"github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/query"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Canonical span authoring input", func() {
	// Canonical span mappings are a helper layered on top; the provider's own
	// field options still steer normalization.
	It("normalizes spans from every field option the provider declares", func() {
		options, err := query.DecodeOptions[OpenTelemetryOptions](map[string]any{
			"traceIdField": "tid", "spanIdField": "sid", "parentIdField": "pid", "serviceField": "svc",
			"operationField": "op", "statusFields": []any{"outcome"}, "dateField": "at",
		})
		Expect(err).NotTo(HaveOccurred())
		row, err := openTelemetryRow(map[string]any{
			"tid": "trace-1", "sid": "span-2", "pid": "span-1", "svc": "checkout", "op": "charge",
			"outcome": "error", "at": "2026-11-02T10:00:00Z", "duration_ms": 1.5,
		}, options)
		Expect(err).NotTo(HaveOccurred())
		Expect(row).To(HaveKeyWithValue("trace_id", "trace-1"))
		Expect(row).To(HaveKeyWithValue("span_id", "span-2"))
		Expect(row).To(HaveKeyWithValue("parent_id", "span-1"))
		Expect(row).To(HaveKeyWithValue("service", "checkout"))
		Expect(row).To(HaveKeyWithValue("operation", "charge"))
		Expect(row).To(HaveKeyWithValue("status", "error"))
	})
	It("unwraps the declared fields before normalizing, and in raw rows too", func() {
		options, err := query.DecodeOptions[OpenTelemetryOptions](map[string]any{
			"unwrap": []any{map[string]any{"field": "custom_attrs", "as": "key_values"}, map[string]any{"field": "payload", "as": "json"}},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(options.Validate()).To(Succeed())
		document := func() map[string]any {
			return map[string]any{
				"traceID": "t", "spanID": "s", "startTime": "2026-11-02T10:00:00Z", "duration_ms": 1,
				"custom_attrs": `[{"key":"region","value":"eu"}]`, "payload": `{"id":7}`,
			}
		}
		row, err := openTelemetryRow(document(), options)
		Expect(err).NotTo(HaveOccurred())
		Expect(row).To(HaveKeyWithValue("custom_attrs", map[string]any{"region": "eu"}))
		Expect(row).To(HaveKeyWithValue("payload", map[string]any{"id": float64(7)}))
		options.RawRows = true
		raw, err := openTelemetryRow(document(), options)
		Expect(err).NotTo(HaveOccurred())
		Expect(raw).To(HaveKeyWithValue("custom_attrs", map[string]any{"region": "eu"}))
	})
	It("refuses an unwrap kind it does not know", func() {
		options, err := query.DecodeOptions[OpenTelemetryOptions](map[string]any{"unwrap": []any{map[string]any{"field": "tags", "as": "yaml"}}})
		Expect(err).NotTo(HaveOccurred())
		Expect(options.Validate()).To(MatchError(ContainSubstring(`unsupported unwrap kind "yaml"`)))
	})
	It("accepts a parent reference type other than CHILD_OF", func() {
		options, err := query.DecodeOptions[OpenTelemetryOptions](map[string]any{"parentRefType": "FOLLOWS_FROM"})
		Expect(err).NotTo(HaveOccurred())
		row, err := openTelemetryRow(map[string]any{
			"traceID": "t", "spanID": "s", "startTime": "2026-11-02T10:00:00Z", "duration_ms": 1,
			"references": []any{map[string]any{"refType": "FOLLOWS_FROM", "spanID": "p"}},
		}, options)
		Expect(err).NotTo(HaveOccurred())
		Expect(row).To(HaveKeyWithValue("parent_id", "p"))
	})
	It("defers normalization until custom identity mappings are evaluated", func() {
		row, err := openTelemetryRow(map[string]any{"custom_trace": "t", "custom_span": "s", "startedAt": "2026-11-02T10:00:00Z", "durationMs": 0.25}, OpenTelemetryOptions{RawRows: true})
		Expect(err).NotTo(HaveOccurred())
		profile := query.Profile{Render: query.RenderTraces, Spans: query.SpanMappings{"traceId": {Source: "custom_trace"}, "spanId": {Source: "custom_span"}}}
		result, err := query.PreviewMapping(context.New(), profile, []query.Row{row})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.NormalizedRows[0]["span_id"]).To(Equal("s"))
	})
})
