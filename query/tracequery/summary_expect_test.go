package tracequery

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// summaryService searches spans through Summaries and a by-ID Read, as a host does.
func summaryService(spans []Span) Service {
	return Service{
		Summaries: func(_ context.Context, r Request) ([]TraceSummary, error) { return summariesOf(spans, r), nil },
		Read: func(_ context.Context, _ Request, o ReadOptions) ([]Span, error) {
			var out []Span
			for _, span := range spans {
				for _, id := range o.IDs {
					if span.TraceID == id {
						out = append(out, span)
					}
				}
			}
			return out, nil
		},
	}
}

// searchBoth runs request through the in-memory search and the summary-backed one, which must agree.
func searchBoth(spans []Span, request Request) SearchResult {
	GinkgoHelper()
	inMemory, err := Search(spans, request)
	Expect(err).NotTo(HaveOccurred())
	viaSummaries, err := summaryService(spans).Search(context.Background(), request)
	Expect(err).NotTo(HaveOccurred())
	if len(inMemory.Traces) < inMemory.Total {
		Expect(viaSummaries.NextToken).NotTo(BeEmpty())
		inMemory.NextToken = viaSummaries.NextToken
	}
	inMemory.AsOf = viaSummaries.AsOf
	Expect(viaSummaries).To(Equal(inMemory))
	return inMemory
}

func foundTraceIDs(result SearchResult) []string {
	ids := []string{}
	for _, trace := range result.Traces {
		ids = append(ids, trace.TraceID)
	}
	return ids
}

var _ = Describe("trace search expectations computed by hand", func() {
	at := time.Date(2026, 10, 29, 10, 0, 0, 0, time.UTC)

	It("includes a span exactly at From and excludes one exactly at Until, to the nanosecond", func() {
		from := time.Date(2026, 10, 29, 10, 0, 0, 123456789, time.UTC)
		until := from.Add(time.Second)
		span := func(id string, started time.Time) Span {
			return Span{TraceID: id, SpanID: "s", Service: "svc", Operation: id, StartedAt: started, DurationMs: 1, Status: "ok"}
		}
		spans := []Span{
			span("one-ns-before-from", from.Add(-time.Nanosecond)), span("at-from", from),
			span("one-ns-before-until", until.Add(-time.Nanosecond)), span("at-until", until),
		}
		result := searchBoth(spans, Request{From: from.Format(time.RFC3339Nano), Until: until.Format(time.RFC3339Nano)})
		Expect(foundTraceIDs(result)).To(Equal([]string{"one-ns-before-until", "at-from"}))
		Expect(result.Total).To(Equal(2))
	})

	Describe("filters over three traces", func() {
		var spans []Span
		var window Request
		BeforeEach(func() {
			spans = []Span{
				{TraceID: "A", SpanID: "root", Service: "web", Operation: "alpha", StartedAt: at, DurationMs: 300, Status: "ok"},
				{TraceID: "A", SpanID: "c1", ParentID: "root", Service: "db", Operation: "q", StartedAt: at.Add(10 * time.Millisecond), DurationMs: 200, Status: "error"},
				{TraceID: "A", SpanID: "c2", ParentID: "root", Service: "db", Operation: "q", StartedAt: at.Add(20 * time.Millisecond), DurationMs: 100, Status: "ok"},
				{TraceID: "B", SpanID: "solo", Service: "web", Operation: "beta", StartedAt: at.Add(time.Second), DurationMs: 50, Status: "ok"},
				{TraceID: "C", SpanID: "root", Service: "web", Operation: "gamma", StartedAt: at.Add(2 * time.Second), DurationMs: 400, Status: "ok"},
				{TraceID: "C", SpanID: "c1", ParentID: "root", Service: "web", Operation: "q", StartedAt: at.Add(2*time.Second + 100*time.Millisecond), DurationMs: 100, Status: "ok"},
			}
			window = Request{From: at.Format(time.RFC3339Nano), Until: at.Add(time.Minute).Format(time.RFC3339Nano)}
		})

		DescribeTable("returns the traces and total worked out by hand", func(change func(*Request), wantIDs []string, wantTotal int) {
			request := window
			change(&request)
			result := searchBoth(spans, request)
			Expect(result.Traces).NotTo(BeNil())
			Expect(foundTraceIDs(result)).To(Equal(wantIDs))
			Expect(result.Total).To(Equal(wantTotal))
		},
			Entry("at least two spans: A and C, newest first", func(r *Request) { r.MinSpans = 2 }, []string{"C", "A"}, 2),
			Entry("a span of at least 250ms: the roots of A and C", func(r *Request) { r.MinDuration = "250ms" }, []string{"C", "A"}, 2),
			Entry("an error status: only A has a failed span", func(r *Request) { r.Statuses = Modes{"error": Include} }, []string{"A"}, 1),
			Entry("an ok status: every trace has a span that did not fail", func(r *Request) { r.Statuses = Modes{"ok": Include} }, []string{"C", "B", "A"}, 3),
			Entry("a short batch keeps the total", func(r *Request) { r.Limit = 1 }, []string{"C"}, 3),
			Entry("an exact batch keeps the total", func(r *Request) { r.Limit = 3 }, []string{"C", "B", "A"}, 3),
		)

		It("reports C's duration and span count as computed by hand", func() {
			result := searchBoth(spans, window)
			Expect(result.Traces[0]).To(Equal(Summary{TraceID: "C", Operation: "gamma", Service: "web", StartedAt: at.Add(2 * time.Second), DurationMs: 400, SpanCount: 2, Services: []string{"web"}}))
		})
	})

	It("rejects a timestamp that is not RFC 3339, in the in-memory search and the summary-backed one", func() {
		for _, request := range []Request{{From: "yesterday"}, {Until: "tomorrow"}} {
			_, err := Search(nil, request)
			Expect(err).To(MatchError(ContainSubstring("invalid timestamp")))
			_, err = summaryService(nil).Search(context.Background(), request)
			Expect(err).To(MatchError(ContainSubstring("invalid timestamp")))
		}
	})
})
