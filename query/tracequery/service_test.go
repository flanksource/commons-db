package tracequery

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("trace reader orchestration", func() {
	It("searches with one whole-traces read and summarizes parents outside the window", func() {
		at := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
		root := Span{TraceID: "trace", SpanID: "root", StartedAt: at, DurationMs: 100, Operation: "root"}
		child := Span{TraceID: "trace", SpanID: "child", ParentID: "root", StartedAt: at.Add(20 * time.Millisecond), DurationMs: 10}
		old := Span{TraceID: "old", SpanID: "root", StartedAt: at.Add(-time.Hour), DurationMs: 5, Operation: "old"}
		spans := []Span{root, child, old}
		request := Request{From: at.Add(10 * time.Millisecond).Format(time.RFC3339Nano), Until: at.Add(time.Second).Format(time.RFC3339Nano), MinSpans: 2}
		var calls []ReadOptions
		var windows []Request
		service := Service{Read: func(_ context.Context, r Request, o ReadOptions) ([]Span, error) {
			calls = append(calls, o)
			windows = append(windows, r)
			return spans, nil
		}}
		result, err := service.Search(context.Background(), request)
		Expect(err).NotTo(HaveOccurred())
		Expect(calls).To(Equal([]ReadOptions{{Traces: true}}))
		Expect(windows[0].From).To(Equal(request.From))
		Expect(windows[0].Until).To(Equal(request.Until))
		expected, err := Search(spans, request)
		Expect(err).NotTo(HaveOccurred())
		Expect(result).To(Equal(expected))
		Expect(result.Traces).To(HaveExactElements(And(HaveField("Operation", "root"), HaveField("SpanCount", 2), HaveField("DurationMs", float64(100)))))
	})
	It("opens a trace with one read by ID that asks for OTLP", func() {
		at := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
		var calls []ReadOptions
		service := Service{Read: func(_ context.Context, r Request, o ReadOptions) ([]Span, error) {
			calls = append(calls, o)
			Expect(r.From).To(BeEmpty())
			return []Span{{TraceID: "trace", SpanID: "root", StartedAt: at, DurationMs: 1}}, nil
		}}
		_, err := service.Trace(context.Background(), Request{}, "trace")
		Expect(err).NotTo(HaveOccurred())
		Expect(calls).To(Equal([]ReadOptions{{IDs: []string{"trace"}, OTLP: true}}))
	})
	It("rejects read options that set both or neither of Traces and IDs", func() {
		service := Service{Read: func(context.Context, Request, ReadOptions) ([]Span, error) { return nil, nil }}
		for _, o := range []ReadOptions{{}, {Traces: true, IDs: []string{"a"}}} {
			_, err := service.ReadSpans(context.Background(), Request{}, o)
			Expect(err).To(HaveOccurred())
		}
	})
	It("passes cancellation to the source and returns its error", func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		service := Service{Read: func(readCtx context.Context, _ Request, _ ReadOptions) ([]Span, error) {
			Expect(readCtx.Err()).To(Equal(context.Canceled))
			return nil, readCtx.Err()
		}}
		_, err := service.Search(ctx, Request{})
		Expect(err).To(MatchError(context.Canceled))
	})
})
