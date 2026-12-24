package tracequery

import (
	"context"
	"fmt"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func permutations(spans []Span) [][]Span {
	if len(spans) <= 1 {
		return [][]Span{spans}
	}
	var result [][]Span
	for i := range spans {
		rest := append(append([]Span{}, spans[:i]...), spans[i+1:]...)
		for _, tail := range permutations(rest) {
			result = append(result, append([]Span{spans[i]}, tail...))
		}
	}
	return result
}

func summariesOf(spans []Span, window Request) []TraceSummary {
	grouped, err := groups(spans)
	Expect(err).NotTo(HaveOccurred())
	result := []TraceSummary{}
	for _, trace := range grouped {
		if slicesAny(trace, func(span Span) bool { return InWindow(span, window) }) {
			result = append(result, MergeSummary(TraceSummary{}, trace...))
		}
	}
	return result
}

func slicesAny(spans []Span, f func(Span) bool) bool {
	for _, span := range spans {
		if f(span) {
			return true
		}
	}
	return false
}

var _ = Describe("trace summaries", func() {
	at := time.Date(2026, 10, 29, 10, 0, 0, 0, time.UTC)
	tied := []Span{
		{TraceID: "t", SpanID: "b-root", Service: "api", Operation: "second root", StartedAt: at, DurationMs: 30, Status: "ok", Attributes: map[string]any{"k": "b"}},
		{TraceID: "t", SpanID: "a-root", Service: "web", Operation: "first root", StartedAt: at, DurationMs: 20, Status: "error", Attributes: map[string]any{"k": "a", "gen_ai.conversation.id": "root-session"}},
		{TraceID: "t", SpanID: "child", ParentID: "a-root", Service: "db", Operation: "query", StartedAt: at.Add(-time.Second), DurationMs: 5000, Status: "ok", Attributes: map[string]any{"gen_ai.conversation.id": "child-session"}},
		{TraceID: "t", SpanID: "late", ParentID: "child", Service: "db", Operation: "tail", StartedAt: at.Add(time.Second), DurationMs: 1, Status: "error", Resource: map[string]any{"host": "h"}},
	}

	untied := []Span{
		{TraceID: "t", SpanID: "a-root", Service: "web", Operation: "first root", StartedAt: at, DurationMs: 20, Status: "error", Attributes: map[string]any{"k": "a", "gen_ai.conversation.id": "root-session"}},
		{TraceID: "t", SpanID: "b-child", ParentID: "a-root", Service: "api", Operation: "second", StartedAt: at.Add(time.Millisecond), DurationMs: 30, Status: "ok", Attributes: map[string]any{"k": "b"}},
		{TraceID: "t", SpanID: "child", ParentID: "a-root", Service: "db", Operation: "query", StartedAt: at.Add(-time.Second), DurationMs: 5000, Status: "ok", Attributes: map[string]any{"gen_ai.conversation.id": "child-session"}},
		{TraceID: "t", SpanID: "late", ParentID: "child", Service: "db", Operation: "tail", StartedAt: at.Add(time.Second), DurationMs: 1, Status: "error", Resource: map[string]any{"host": "h"}},
	}

	It("breaks the ties the span-based search left to input order: the lowest span ID of equally-early roots, of equally-early rootless spans and of equally-early sessions", func() {
		roots := []Span{
			{TraceID: "r", SpanID: "b", Operation: "second", StartedAt: at, DurationMs: 1, Attributes: map[string]any{"gen_ai.conversation.id": "session-b"}},
			{TraceID: "r", SpanID: "a", Operation: "first", StartedAt: at, DurationMs: 1, Attributes: map[string]any{"gen_ai.conversation.id": "session-a"}},
		}
		rootless := []Span{
			{TraceID: "l", SpanID: "y", ParentID: "gone", Operation: "second", StartedAt: at, DurationMs: 1, Attributes: map[string]any{"gen_ai.conversation.id": "session-y"}},
			{TraceID: "l", SpanID: "x", ParentID: "gone", Operation: "first", StartedAt: at, DurationMs: 1, Attributes: map[string]any{"gen_ai.conversation.id": "session-x"}},
		}
		claims := []Span{
			{TraceID: "c", SpanID: "root", Operation: "root", StartedAt: at, DurationMs: 1},
			{TraceID: "c", SpanID: "m", ParentID: "root", StartedAt: at.Add(time.Second), DurationMs: 1, Attributes: map[string]any{"gen_ai.conversation.id": "session-m"}},
			{TraceID: "c", SpanID: "k", ParentID: "root", StartedAt: at.Add(time.Second), DurationMs: 1, Attributes: map[string]any{"gen_ai.conversation.id": "session-k"}},
		}
		for _, order := range [][]Span{roots, {roots[1], roots[0]}} {
			merged := MergeSummary(TraceSummary{}, order...)
			Expect([]string{merged.Operation, merged.Session}).To(Equal([]string{"first", "session-a"}))
		}
		for _, order := range [][]Span{rootless, {rootless[1], rootless[0]}} {
			merged := MergeSummary(TraceSummary{}, order...)
			Expect([]string{merged.Operation, merged.Session}).To(Equal([]string{"first", "session-x"}))
		}
		for _, order := range permutations(claims) {
			Expect(MergeSummary(TraceSummary{}, order...).Session).To(Equal("session-k"))
		}
	})

	It("merges to one summary whatever the order spans arrive in or are split across merges", func() {
		want := MergeSummary(TraceSummary{}, tied...)
		Expect(want.Operation).To(Equal("first root"), "the parentless span with the lowest span ID wins a start tie")
		Expect(want.SpanCount).To(Equal(4))
		Expect(want.Errors).To(Equal(2))
		Expect(want.Session).To(Equal("root-session"))
		for _, order := range permutations(tied) {
			Expect(MergeSummary(TraceSummary{}, order...)).To(Equal(want))
			for cut := 1; cut < len(order); cut++ {
				left, right := MergeSummary(TraceSummary{}, order[:cut]...), MergeSummary(TraceSummary{}, order[cut:]...)
				Expect(MergeSummaries(left, right)).To(Equal(want))
				Expect(MergeSummaries(right, left)).To(Equal(want))
				Expect(MergeSummary(left, order[cut:]...)).To(Equal(want))
			}
		}
	})

	It("names a rootless trace's operation after its earliest span and its session after the earliest span naming one", func() {
		rootless := []Span{tied[1], tied[2], tied[3]}
		for i := range rootless {
			if rootless[i].ParentID == "" {
				rootless[i].ParentID = "absent"
			}
		}
		rootless[0].Attributes, rootless[1].Attributes = nil, nil
		rootless[2].Attributes = map[string]any{"gen_ai.conversation.id": "late-session"}
		for _, order := range permutations(rootless) {
			merged := MergeSummary(TraceSummary{}, order...)
			Expect(merged.Operation).To(Equal("query"))
			Expect(merged.Session).To(Equal("late-session"))
		}
	})

	It("lists the root span's scope, its scalar span attributes as tags and its resource attributes as process tags, whatever the merge order", func() {
		trace := []Span{
			{TraceID: "p", SpanID: "root", Service: "web", Operation: "GET /", StartedAt: at, DurationMs: 10, Scope: "example-http",
				Attributes: map[string]any{"http.method": "GET", "http.status_code": int64(200), "nested": map[string]any{"a": 1}},
				Resource:   map[string]any{"service.name": "web", "host.name": "web-0"}},
			{TraceID: "p", SpanID: "child", ParentID: "root", Service: "db", Operation: "query", StartedAt: at.Add(time.Millisecond), DurationMs: 2, Scope: "example-sql",
				Attributes: map[string]any{"db.system": "postgresql"}, Resource: map[string]any{"service.name": "db"}},
		}
		for _, order := range permutations(trace) {
			summary := MergeSummary(TraceSummary{}, order...).Summary()
			Expect([]any{summary.Scope, summary.Tags, summary.ProcessTags}).To(Equal([]any{
				"example-http",
				map[string]string{"http.method": "GET", "http.status_code": "200"},
				map[string]string{"service.name": "web", "host.name": "web-0"},
			}))
		}
	})

	It("refuses to merge spans of another trace", func() {
		Expect(func() {
			MergeSummary(MergeSummary(TraceSummary{}, tied...), Span{TraceID: "other", SpanID: "x", StartedAt: at})
		}).To(Panic())
	})

	Describe("searching summaries", func() {
		var spans []Span
		BeforeEach(func() {
			spans = append([]Span{}, untied...)
			for i := 0; i < 6; i++ {
				id := fmt.Sprintf("trace-%d", i)
				start := at.Add(time.Duration(i) * time.Minute)
				spans = append(spans,
					Span{TraceID: id, SpanID: "root", Service: "checkout", Operation: fmt.Sprintf("op-%d", i%3), StartedAt: start, DurationMs: float64(10 * (i + 1)), Status: "ok", Attributes: map[string]any{"http.method": "GET", "n": i, "long": strings.Repeat("x", maxAttributeValueLength+1)}, Resource: map[string]any{"long": "short"}},
					Span{TraceID: id, SpanID: "child", ParentID: "root", Service: []string{"payments", "db"}[i%2], Operation: "work", StartedAt: start.Add(time.Millisecond), DurationMs: 5, Status: []string{"ok", "error"}[i%2], Attributes: map[string]any{"http.status_code": 500 + i}},
					Span{TraceID: id, SpanID: "old", ParentID: "root", Service: "checkout", Operation: "early", StartedAt: start.Add(-time.Hour), DurationMs: 1, Status: "ok", Attributes: map[string]any{"gen_ai.conversation.id": fmt.Sprintf("s-%d", i%2)}},
				)
			}
		})

		DescribeTable("returns exactly what the span-based search returned before summaries", func(request Request) {
			request.From = at.Add(-time.Minute).Format(time.RFC3339Nano)
			request.Until = at.Add(4 * time.Minute).Format(time.RFC3339Nano)
			want, err := oldSearch(spans, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(want.Total).To(BeNumerically(">", 0), "the fixture must match something")
			inMemory, err := Search(spans, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(inMemory).To(Equal(want))
			var reads []ReadOptions
			service := Service{
				Summaries: func(_ context.Context, r Request) ([]TraceSummary, error) { return summariesOf(spans, r), nil },
				Read: func(_ context.Context, _ Request, o ReadOptions) ([]Span, error) {
					Expect(o.IDs).NotTo(BeEmpty(), "summaries never read a whole window")
					reads = append(reads, o)
					wanted := map[string]bool{}
					for _, id := range o.IDs {
						wanted[id] = true
					}
					var out []Span
					for _, span := range spans {
						if wanted[span.TraceID] {
							out = append(out, span)
						}
					}
					return out, nil
				},
			}
			got, err := service.Search(context.Background(), request)
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(Equal(want))
			if len(request.filters()) == 0 {
				Expect(reads).To(BeEmpty(), "only a filter on spans loads them")
			} else {
				Expect(reads).NotTo(BeEmpty())
			}
		},
			Entry("everything", Request{}),
			Entry("attribute include", Request{Attributes: Modes{"http.status_code=50*": Include}, And: []SpanFilter{{Attributes: Modes{"http.method": Include}}}}),
			Entry("attribute exclude", Request{Attributes: Modes{"http.status_code=501": Exclude}}),
			Entry("statuses", Request{Statuses: Modes{"error": Include}}),
			Entry("ok only", Request{Statuses: Modes{"ok": Include}}),
			Entry("operations", Request{Operations: Modes{"op-1": Include, "work": Include}}),
			Entry("services", Request{Services: Modes{"db": Include, "web": Exclude}}),
			Entry("min spans", Request{MinSpans: 3}),
			Entry("min and max duration", Request{MinDuration: "30ms", MaxDuration: "3700s"}),
			Entry("offset and limit", Request{Offset: 1, Limit: 2}),
			Entry("an out of range offset", Request{Offset: 50}),
			Entry("a single trace", Request{TraceID: "trace-2"}),
			Entry("attributes with paging and a status", Request{Attributes: Modes{"http.status_code": Include}, Statuses: Modes{"error": Include}, Limit: 1, Offset: 1}),
		)

		It("fails loudly when a candidate trace has no spans to check attributes against", func() {
			service := Service{
				Summaries: func(_ context.Context, r Request) ([]TraceSummary, error) { return summariesOf(spans, r), nil },
				Read:      func(context.Context, Request, ReadOptions) ([]Span, error) { return nil, nil },
			}
			_, err := service.Search(context.Background(), Request{From: at.Add(-time.Minute).Format(time.RFC3339Nano), Until: at.Add(time.Hour).Format(time.RFC3339Nano), Attributes: Modes{"n": Include}})
			Expect(err).To(MatchError(ContainSubstring("no spans")))
		})

		It("refuses Summaries without a Read", func() {
			_, err := Service{Summaries: func(context.Context, Request) ([]TraceSummary, error) { return nil, nil }}.Search(context.Background(), Request{})
			Expect(err).To(HaveOccurred())
		})

		It("checks attributes on the newest traces that fit the span limit, in reads within it, and reports the rest as truncated", func() {
			const limit, perTrace = 7, 3
			var traces []Span
			for i := range 4 {
				id := fmt.Sprintf("limited-%d", i)
				start := at.Add(time.Duration(i) * time.Minute)
				traces = append(traces,
					Span{TraceID: id, SpanID: "root", Operation: "op", StartedAt: start, DurationMs: 1, Status: "ok", Attributes: map[string]any{"k": "v"}},
					Span{TraceID: id, SpanID: "a", ParentID: "root", StartedAt: start, DurationMs: 1, Status: "ok"},
					Span{TraceID: id, SpanID: "b", ParentID: "root", StartedAt: start, DurationMs: 1, Status: "ok"},
				)
			}
			summaries := summariesOf(traces, Request{})
			grouped, err := groups(traces)
			Expect(err).NotTo(HaveOccurred())
			var reads []int
			load := func(ids []string) (map[string][]Span, error) {
				result, loaded := map[string][]Span{}, 0
				for _, id := range ids {
					result[id] = grouped[id]
					loaded += len(grouped[id])
				}
				reads = append(reads, loaded)
				return result, nil
			}
			result, err := searchSummaries(summaries, Request{Attributes: Modes{"k=v": Include}}, load, limit)
			Expect(err).NotTo(HaveOccurred())
			Expect([]any{listedIDs(result.Traces), result.Truncated, reads}).To(Equal([]any{
				[]string{"limited-3", "limited-2"},
				&Truncation{SpanLimit: limit, CheckedTraces: 2, CandidateTraces: 4},
				[]int{2 * perTrace},
			}))
			unfiltered, err := searchSummaries(summaries, Request{}, load, limit)
			Expect(err).NotTo(HaveOccurred())
			Expect([]any{len(unfiltered.Traces), unfiltered.Truncated}).To(Equal([]any{4, (*Truncation)(nil)}))
		})
	})
})

func listedIDs(traces []Summary) []string {
	ids := make([]string, len(traces))
	for i, trace := range traces {
		ids[i] = trace.TraceID
	}
	return ids
}
