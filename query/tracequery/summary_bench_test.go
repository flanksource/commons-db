package tracequery

import (
	"fmt"
	"testing"
	"time"
)

// benchmarkTrace is a trace of spans that each carry attributeCount scalar span and resource attributes, as instrumented services emit.
func benchmarkTrace(spanCount, attributeCount int) []Span {
	at := time.Date(2026, 10, 29, 10, 0, 0, 0, time.UTC)
	spans := make([]Span, spanCount)
	for i := range spans {
		attributes, resource := map[string]any{}, map[string]any{}
		for k := range attributeCount {
			attributes[fmt.Sprintf("attribute.%d", k)] = fmt.Sprintf("value-%d-%d", i, k)
			resource[fmt.Sprintf("resource.%d", k)] = int64(k)
		}
		spans[i] = Span{TraceID: "trace", SpanID: fmt.Sprintf("span-%05d", i), Service: "svc", Operation: "op", StartedAt: at.Add(time.Duration(i) * time.Millisecond), DurationMs: 3, Status: "ok", Attributes: attributes, Resource: resource}
		if i > 0 {
			spans[i].ParentID = "span-00000"
		}
	}
	return spans
}

func BenchmarkMergeSummary(b *testing.B) {
	spans := benchmarkTrace(500, 30)
	b.ReportAllocs()
	for b.Loop() {
		MergeSummary(TraceSummary{}, spans...)
	}
}
