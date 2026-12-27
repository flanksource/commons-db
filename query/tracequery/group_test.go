package tracequery

import (
	"context"
	"fmt"
	"slices"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("OpenSearch search by groups of span filters", func() {
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
	window := Request{Source: "search", Index: "traces-*", Format: "jaeger", From: at.Add(-3 * time.Hour).Format(time.RFC3339Nano), Until: at.Add(time.Minute).Format(time.RFC3339Nano)}
	search := func(index *jaegerIndex, change func(*Request)) SearchResult {
		request := window
		change(&request)
		result, err := jaegerService(index, nil).Search(context.Background(), request)
		ExpectWithOffset(1, err).NotTo(HaveOccurred())
		return result
	}
	// noise is n single-span traces, one a second, newer than at.
	noise := func(n int, docs ...map[string]any) *jaegerIndex {
		for i := range n {
			docs = append(docs, jaegerSpan(fmt.Sprintf("other-%05d", i), fmt.Sprintf("noise-%05d", i), "", "noise", at.Add(time.Second)))
		}
		return &jaegerIndex{mapping: mappingOf(nestedTags), docs: docs}
	}
	checkout := func() []map[string]any {
		slow := jaegerSpan("wanted", "root", "", "web", at)
		slow["duration"] = float64(500_000)
		return []map[string]any{slow, jaegerSpan("wanted", "child", "root", "db", at.Add(100*time.Millisecond), "error", "true", "plan", "X")}
	}

	It("matches filters on one span within a group, and on any span across groups", func() {
		index := noise(5, checkout()...)
		both := func(r *Request) { r.Services, r.Statuses = Modes{"web": Include}, Modes{"error": Include} }
		Expect(search(index, both).Traces).To(BeEmpty(), "the failed span is in db")
		apart := func(r *Request) {
			r.Services, r.And = Modes{"web": Include}, []SpanFilter{{Statuses: Modes{"error": Include}}}
		}
		Expect(listedIDs(search(index, apart).Traces)).To(Equal([]string{"wanted"}))
	})

	DescribeTable("finds a match behind more newer traces than a page or a batch", func(filter func(*Request)) {
		index := noise(6*firstBatch+1, checkout()...)
		result := search(index, filter)
		Expect(listedIDs(result.Traces)).To(Equal([]string{"wanted"}))
		Expect([]any{result.Total, result.TotalIsMinimum}).To(Equal([]any{1, false}))
		Expect(readTraces(index)).To(HaveExactElements("wanted"))
	},
		Entry("a minimum span count", func(r *Request) { r.MinSpans = 2 }),
		Entry("an error", func(r *Request) { r.Statuses = Modes{"error": Include} }),
		Entry("an operation", func(r *Request) { r.Operations = Modes{"child": Include} }),
		Entry("an excluded service", func(r *Request) { r.Services = Modes{"noise": Exclude} }),
		Entry("a minimum duration", func(r *Request) { r.MinDuration = "400ms" }),
		Entry("a wildcard", func(r *Request) { r.Attributes = Modes{"service.name=*eb": Include} }),
		Entry("two groups", func(r *Request) {
			r.Services, r.And = Modes{"db": Include}, []SpanFilter{{Services: Modes{"web": Include}}}
		}),
	)

	It("pages in order without repeats, reading only the page's traces", func() {
		index := &jaegerIndex{mapping: mappingOf(nestedTags)}
		want := []string{}
		for i := range 25 {
			id := fmt.Sprintf("trace-%02d", i)
			want = append(want, id)
			// Spread over the slices the window is searched in.
			index.docs = append(index.docs, jaegerSpan(id, id, "", "web", at.Add(-time.Duration(i*i)*15*time.Second)))
		}
		got := []string{}
		service := jaegerService(index, nil)
		request := window
		request.Limit = 10
		for offset := 0; offset < 30; offset += 10 {
			index.reads = nil
			result, err := service.Search(context.Background(), request)
			Expect(err).NotTo(HaveOccurred())
			request = Request{Source: window.Source, ContinuationToken: result.NextToken}
			Expect(result.Total).To(Equal(25))
			if len(result.Traces) > 0 {
				Expect(readTraces(index)).To(ConsistOf(listedIDs(result.Traces)))
			}
			got = append(got, listedIDs(result.Traces)...)
		}
		Expect(got).To(Equal(want))
	})

	DescribeTable("continues a search while spans arrive, listing no trace twice", func(change func(*Request)) {
		index := &jaegerIndex{mapping: mappingOf(nestedTags)}
		add := func(id string, started time.Time) {
			index.docs = append(index.docs, jaegerSpan(id, id+"-root", "", "web", started), jaegerSpan(id, id+"-child", id+"-root", "db", started))
		}
		for i := range 30 {
			add(fmt.Sprintf("trace-%02d", i), at.Add(-time.Duration(i)*time.Second))
		}
		service := jaegerService(index, nil)
		page := func(token string) SearchResult {
			request := Request{Source: "search", Index: "traces-*", Format: "jaeger", Lookback: "1h", Limit: 10}
			change(&request)
			if token != "" {
				request = Request{Source: "search", ContinuationToken: token}
			}
			result, err := service.Search(context.Background(), request)
			ExpectWithOffset(1, err).NotTo(HaveOccurred())
			return result
		}
		first := page("")
		// New traces, late ones inside the window, and late spans of listed and unlisted ones.
		for i := range 6 {
			add(fmt.Sprintf("late-%02d", i), at.Add(time.Duration(i)*time.Second))
			add(fmt.Sprintf("new-%02d", i), time.Now().Add(time.Second))
		}
		index.docs = append(index.docs, jaegerSpan("trace-05", "again", "trace-05-root", "web", at.Add(10*time.Second)))
		second := page(first.NextToken)
		third := page(second.NextToken)
		pages := slices.Concat(listedIDs(first.Traces), listedIDs(second.Traces), listedIDs(third.Traces))
		Expect(pages).To(HaveLen(30))
		Expect(slices.Compact(slices.Sorted(slices.Values(pages)))).To(HaveLen(30), "a trace is on two pages")
		Expect(listedIDs(page(first.NextToken).Traces)).To(Equal(listedIDs(second.Traces)), "a retried continuation")
		Expect([]string{first.AsOf, second.AsOf}).To(HaveEach(first.AsOf))
		fresh := page("")
		Expect(fresh.AsOf).NotTo(Equal(first.AsOf))
		Expect(listedIDs(fresh.Traces)).To(ContainElement("late-05"), "a new search finds what arrived")
	},
		Entry("by one filter", func(*Request) {}),
		Entry("checked in batches", func(r *Request) { r.MinSpans = 2 }),
	)

	It("does not wait for a count that takes much longer than the page", func() {
		index := noise(20)
		index.countTakes = 4 * time.Second
		service := jaegerService(index, nil)
		started := time.Now()
		req := window
		req.Limit = 10
		result, err := service.Search(context.Background(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect([]any{len(result.Traces), result.Total, result.TotalIsMinimum}).To(Equal([]any{10, 20, false}))
		Expect(time.Since(started)).To(BeNumerically("<", 4*time.Second))
		last, err := service.Search(context.Background(), Request{Source: "search", ContinuationToken: result.NextToken})
		Expect(err).NotTo(HaveOccurred())
		Expect([]any{len(last.Traces), last.Total, last.TotalIsMinimum}).To(Equal([]any{10, 20, false}), "the last page says how many there are")
	})

	It("says a total is a minimum when it stops at a full page", func() {
		index := &jaegerIndex{mapping: mappingOf(nestedTags)}
		for i := range firstBatch + 10 {
			id := fmt.Sprintf("trace-%05d", i)
			index.docs = append(index.docs, jaegerSpan(id, id+"-root", "", "web", at), jaegerSpan(id, id+"-child", id+"-root", "db", at))
		}
		result := search(index, func(r *Request) { r.MinSpans, r.Limit = 2, 5 })
		Expect([]any{len(result.Traces), result.Total, result.TotalIsMinimum}).To(Equal([]any{5, 5, true}))
	})

	It("returns whole traces beyond the old span budget", func() {
		index := &jaegerIndex{mapping: mappingOf(nestedTags), docs: []map[string]any{jaegerSpan("small", "small", "", "web", at.Add(time.Second))}}
		for i := range 20001 {
			index.docs = append(index.docs, jaegerSpan("big", fmt.Sprintf("big-%d", i), "", "web", at))
		}
		result := search(index, func(*Request) {})
		Expect(listedIDs(result.Traces)).To(Equal([]string{"small", "big"}))
		Expect(result.Traces[1].SpanCount).To(Equal(20001))
	})

	It("agrees with a search of the same spans in memory", func() {
		index := noise(5, checkout()...)
		spans, err := jaegerService(index, nil).ReadSpans(context.Background(), window, ReadOptions{IDs: []string{"wanted", "other-00000", "other-00001", "other-00002", "other-00003", "other-00004"}})
		Expect(err).NotTo(HaveOccurred())
		for _, filter := range []SpanFilter{{}, {Statuses: Modes{"ok": Include}}, {Statuses: Modes{"error": Exclude}, Services: Modes{"db": Include}}, {Attributes: Modes{"plan": Exclude}},
			{Attributes: Modes{"plan=X": Include, "error": Include}}, {MaxDuration: "1ms"}, {MinDuration: "2ms"}, {Operations: Modes{"root": Exclude}, Services: Modes{"noise": Exclude}}} {
			change := func(r *Request) { *r = r.with(filter) }
			request := window
			change(&request)
			want, err := Search(spans, request)
			Expect(err).NotTo(HaveOccurred())
			got := listedIDs(search(index, change).Traces)
			Expect(slices.Sorted(slices.Values(got))).To(Equal(slices.Sorted(slices.Values(listedIDs(want.Traces)))), toJSON(filter))
		}
	})

	It("reads each span as normalization does, whichever source holds a value", func() {
		span := func(id string, process map[string]string, tags ...string) map[string]any {
			doc := jaegerSpan(id, id, "", "web", at, tags...)
			entries := []any{}
			for key, value := range process {
				entries = append(entries, map[string]any{"key": key, "value": value})
			}
			doc["process"].(map[string]any)["tags"] = entries
			return doc
		}
		explicit := span("explicit-ok", nil, "error", "true")
		explicit["status"] = "ok"
		both := span("both-tags", nil, "plan", "Y", "error", "true")
		both["tag"] = map[string]any{"plan": "X", "error": "false"}
		index := &jaegerIndex{mapping: mappingOf(bothTagShapes, map[string]string{"status": "keyword"}), docs: []map[string]any{
			span("own-plan", map[string]string{"plan": "Y"}, "plan", "X"), span("resource-plan", map[string]string{"plan": "Y"}),
			span("named-service", nil, "service.name", "worker"), explicit,
			span("shouted", nil, "error", "TRUE"), span("code", nil, "otel.status_code", "STATUS_CODE_ERROR"),
			span("overruled", nil, "error", "false", "otel.status_code", "ERROR"),
			span("mixed-case", nil, "error", "eRRoR"), both,
			span("status-code", nil, "status.code", "2"), span("status-tag", nil, "status", "ERROR"),
			span("code-overrules", nil, "status.code", "OK", "status", "error", "error", "true"),
			span("status-overrules", nil, "status", "ok", "error", "true"),
		}}
		ids := []string{"status-code", "status-tag", "code-overrules", "status-overrules", "both-tags", "mixed-case", "own-plan", "resource-plan", "named-service", "explicit-ok", "shouted", "code", "overruled"}
		spans, err := jaegerService(index, nil).ReadSpans(context.Background(), window, ReadOptions{IDs: ids})
		Expect(err).NotTo(HaveOccurred())
		for _, filter := range []SpanFilter{
			{Attributes: Modes{"plan=X": Include}}, {Attributes: Modes{"plan=Y": Include}}, {Attributes: Modes{"plan=Y": Exclude}}, {Attributes: Modes{"plan": Exclude}},
			{Attributes: Modes{"service.name=worker": Include}}, {Attributes: Modes{"service.name=web": Include}}, {Attributes: Modes{"service.name=w*": Include}},
			{Statuses: Modes{"error": Include}}, {Statuses: Modes{"ok": Include}},
		} {
			want, err := Search(spans, window.with(filter))
			Expect(err).NotTo(HaveOccurred())
			got := listedIDs(search(index, func(r *Request) { *r = r.with(filter) }).Traces)
			Expect(slices.Sorted(slices.Values(got))).To(Equal(slices.Sorted(slices.Values(listedIDs(want.Traces)))), toJSON(filter))
		}
		Expect(listedIDs(search(index, func(r *Request) { r.Statuses = Modes{"error": Include} }).Traces)).To(ConsistOf("shouted", "code", "mixed-case", "status-code", "status-tag"))
	})

	It("reads a status code an index maps as a number, under an object", func() {
		span := func(id string, tag map[string]any) map[string]any {
			doc := jaegerSpan(id, id, "", "web", at)
			doc["tag"] = tag
			return doc
		}
		code := func(value float64) map[string]any { return map[string]any{"code": value} }
		index := &jaegerIndex{
			mapping: mappingOf(tagsAsFields, map[string]string{"tag.status": "object", "tag.status.code": "long", "tag.error": "boolean"}),
			docs: []map[string]any{
				span("failed", map[string]any{"status": code(2)}), span("passed", map[string]any{"status": code(1), "error": true}),
				span("tagged", map[string]any{"error": true}), span("unset", map[string]any{}),
			},
		}
		spans, err := jaegerService(index, nil).ReadSpans(context.Background(), window, ReadOptions{IDs: []string{"failed", "passed", "tagged", "unset"}})
		Expect(err).NotTo(HaveOccurred())
		statuses := map[string]string{}
		for _, read := range spans {
			statuses[read.SpanID] = read.Status
		}
		Expect(statuses).To(Equal(map[string]string{"failed": "error", "passed": "ok", "tagged": "error", "unset": "unset"}))
		Expect(listedIDs(search(index, func(r *Request) { r.Statuses = Modes{"error": Include} }).Traces)).To(ConsistOf("failed", "tagged"))
		Expect(listedIDs(search(index, func(r *Request) { r.Statuses = Modes{"ok": Include} }).Traces)).To(ConsistOf("passed", "unset"))
		Expect(toJSON(index.queries)).To(ContainSubstring(`{"terms":{"tag.status.code":["2"]}}`), "OpenSearch refuses a word, or to ignore case, on a number")
	})

	It("filters on service.name, and offers it, where no field is mapped for the service", func() {
		mapping := mappingOf(nestedTags)
		delete(mapping, "process.serviceName")
		resource := jaegerSpan("resource", "resource", "", "", at)
		resource["process"].(map[string]any)["tags"] = []any{map[string]any{"key": "service.name", "value": "api"}}
		index := &jaegerIndex{mapping: mapping, docs: []map[string]any{jaegerSpan("own", "own", "", "", at, "service.name", "worker"), resource}}
		for service, want := range map[string]string{"worker": "own", "api": "resource"} {
			Expect(listedIDs(search(index, func(r *Request) { r.Attributes = Modes{"service.name=" + service: Include} }).Traces)).To(ConsistOf(want))
		}
		offered, err := jaegerService(index, nil).Lookup(context.Background(), window, Lookup{Filter: "attribute:service.name"})
		Expect(err).NotTo(HaveOccurred())
		Expect(offered.Filters["attribute:service.name"].Counts).To(Equal(map[string]int{"service.name=worker": 1, "service.name=api": 1}))
	})

	It("lists traces in one order whatever the size of the page", func() {
		index := &jaegerIndex{mapping: mappingOf(nestedTags), docs: []map[string]any{
			jaegerSpan("long", "long-root", "", "web", at.Add(-time.Hour)), jaegerSpan("long", "long-end", "long-root", "web", at),
			jaegerSpan("short", "short-root", "", "web", at.Add(-time.Second)),
		}}
		for limit, want := range map[int][]string{1: {"long"}, 2: {"long", "short"}} {
			Expect(listedIDs(search(index, func(r *Request) { r.Limit = limit }).Traces)).To(Equal(want))
		}
	})

	It("rejects a stale continuation", func() {
		_, err := jaegerService(noise(3), nil).Search(context.Background(), Request{Source: "search", ContinuationToken: "gone"})
		Expect(err).To(MatchError(errExpired))
	})
	It("reads an index that allows fewer hits than the default", func() {
		index := noise(3)
		index.resultWindow = 1000
		Expect(search(index, func(*Request) {}).Traces).To(HaveLen(3))
	})

	It("checks batch after batch of an index that allows fewer hits than one", func() {
		index := noise(0, checkout()...)
		for i := range 2500 {
			id := fmt.Sprintf("other-%05d", i)
			index.docs = append(index.docs, jaegerSpan(id, id, "", "noise", at.Add(time.Duration(i+1)*10*time.Millisecond)))
		}
		index.resultWindow = 800
		result := search(index, func(r *Request) { r.MinSpans = 2 })
		Expect(listedIDs(result.Traces)).To(Equal([]string{"wanted"}))
		Expect([]any{result.Total, result.TotalIsMinimum}).To(Equal([]any{1, false}))
	})

	DescribeTable("continues through restricted result windows", func(n int) {
		index := noise(n)
		index.resultWindow = 15
		service := jaegerService(index, nil)
		req := window
		req.Limit = 10
		var ids []string
		for {
			result, err := service.Search(context.Background(), req)
			Expect(err).NotTo(HaveOccurred())
			ids = append(ids, listedIDs(result.Traces)...)
			if result.NextToken == "" {
				Expect(result.Total).To(Equal(n))
				break
			}
			req = Request{Source: window.Source, ContinuationToken: result.NextToken}
		}
		Expect(ids).To(HaveLen(n))
		Expect(slices.Compact(ids)).To(HaveLen(n))
	}, Entry("empty", 0), Entry("short", 3), Entry("exact", 15), Entry("beyond window", 20))
	Describe("what a filter offers", func() {
		offer := func(index *jaegerIndex, request Request, lookup Lookup) map[string]int {
			result, err := jaegerService(index, nil).Lookup(context.Background(), request, lookup)
			ExpectWithOffset(1, err).NotTo(HaveOccurred())
			ExpectWithOffset(1, result.RefreshAfterMs).To(BeNumerically(">", 0))
			return result.Filters[lookup.Filter].Counts
		}

		It("is narrowed by its siblings but not by itself", func() {
			request := window
			request.Services, request.Attributes = Modes{"web": Include}, Modes{"plan=X": Include}
			Expect(offer(noise(3, checkout()...), request, Lookup{Filter: "services"})).To(Equal(map[string]int{"db": 1}))
		})

		It("names attributes, then the values of one", func() {
			Expect(offer(noise(3, checkout()...), window, Lookup{Filter: "attributes"})).To(Equal(map[string]int{"error": 1, "plan": 1}))
			Expect(offer(noise(3, checkout()...), window, Lookup{Filter: "attribute:plan"})).To(Equal(map[string]int{"plan=X": 1}))
		})

		It("comes, for a further group, from the traces the first one finds", func() {
			request := window
			request.Services, request.And = Modes{"web": Include}, []SpanFilter{{}}
			Expect(offer(noise(3, checkout()...), request, Lookup{Filter: "services", Group: 1})).To(Equal(map[string]int{"db": 1, "web": 1}))
		})

		It("is nothing for a further group when the first finds no trace", func() {
			request := window
			request.Services, request.And = Modes{"gone": Include}, []SpanFilter{{}}
			Expect(offer(noise(3, checkout()...), request, Lookup{Filter: "services", Group: 1})).To(BeEmpty())
		})

		It("has the values of an attribute from both places an index keeps it", func() {
			field := jaegerSpan("as-field", "as-field", "", "web", at)
			field["tag"] = map[string]any{"oipa@plan@guid": "A"}
			index := &jaegerIndex{mapping: bothTagShapes, docs: []map[string]any{field, jaegerSpan("as-list", "as-list", "", "web", at, "oipa.plan.guid", "B")}}
			Expect(offer(index, window, Lookup{Filter: "attribute:oipa.plan.guid"})).To(Equal(map[string]int{"oipa.plan.guid=A": 1, "oipa.plan.guid=B": 1}))
		})

		It("leaves out the values another place overrules", func() {
			span := func(id, service, resource string, tags ...string) map[string]any {
				doc := jaegerSpan(id, id, "", service, at, tags...)
				doc["process"].(map[string]any)["tags"] = []any{map[string]any{"key": "oipa.plan.guid", "value": resource}}
				return doc
			}
			field := span("field", "web", "resource-1", "oipa.plan.guid", "list-1")
			field["tag"] = map[string]any{"oipa@plan@guid": "field-1"}
			index := &jaegerIndex{mapping: bothTagShapes, docs: []map[string]any{field,
				span("list", "web", "resource-2", "oipa.plan.guid", "list-2"), span("resource", "api", "resource-3", "service.name", "worker")}}
			Expect(offer(index, window, Lookup{Filter: "attribute:oipa.plan.guid"})).To(Equal(map[string]int{"oipa.plan.guid=field-1": 1, "oipa.plan.guid=list-2": 1, "oipa.plan.guid=resource-3": 1}))
			Expect(offer(index, window, Lookup{Filter: "attribute:service.name"})).To(Equal(map[string]int{"service.name=web": 2, "service.name=worker": 1}))
		})

		It("is remembered for a relative window, and kept apart from another window's", func() {
			index := noise(3, checkout()...)
			service := jaegerService(index, nil)
			ask := func(lookback string) {
				_, err := service.Lookup(context.Background(), Request{Source: "search", Index: "traces-*", Format: "jaeger", Lookback: lookback}, Lookup{Filter: "services"})
				Expect(err).NotTo(HaveOccurred())
			}
			ask("1h")
			ask("1h")
			Expect(index.queries).To(HaveLen(1))
			ask("2h")
			Expect(index.queries).To(HaveLen(2))
		})
	})
})
