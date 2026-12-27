package tracequery

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// checksOf are the named span filters a read of whole traces tests each span by.
func checksOf(b clause) []any {
	conditions, _ := b["query"].(clause)["bool"].(clause)
	checks, _ := conditions["should"].([]any)
	if len(checks) == 0 || checks[0].(clause)["bool"].(clause)["_name"] == nil {
		return nil
	}
	return checks
}

// respondScan answers the two reads of a trace search: spans newest first, for
// the traces they belong to, and the whole traces by trace and span ID.
func (x *jaegerIndex) respondScan(w http.ResponseWriter, b, shards clause) {
	q, checks := b["query"].(clause), checksOf(b)
	if checks != nil {
		q = clause{"bool": clause{"filter": q["bool"].(clause)["filter"]}}
	}
	if b["search_after"] == nil {
		x.queries = append(x.queries, q)
		if checks != nil {
			x.reads = append(x.reads, q)
		}
	}
	type sorted struct {
		field string
		desc  bool
	}
	var sorts []sorted
	for _, by := range b["sort"].([]any) {
		for field, direction := range by.(clause) {
			sorts = append(sorts, sorted{field, direction == "desc"})
		}
	}
	order := func(a, b []any) int {
		for i, by := range sorts {
			var c int
			if number, ok := a[i].(float64); ok {
				c = cmp.Compare(number, b[i].(float64))
			} else {
				c = cmp.Compare(a[i].(string), b[i].(string))
			}
			if by.desc {
				c = -c
			}
			if c != 0 {
				return c
			}
		}
		return 0
	}
	after, _ := b["search_after"].([]any)
	hits := []clause{}
	for _, doc := range x.docs {
		key := make([]any, len(sorts))
		for i, by := range sorts {
			key[i] = lookup(doc, by.field)
		}
		if after != nil && order(key, after) <= 0 || !matches(q, doc) {
			continue
		}
		names := []string{}
		for _, check := range checks {
			cond := check.(clause)["bool"].(clause)
			if matchesBool(cond, doc) {
				names = append(names, cond["_name"].(string))
			}
		}
		hits = append(hits, clause{"_index": "traces-example", "_id": doc["spanID"], "_source": doc, "sort": key, "matched_queries": names})
	}
	slices.SortFunc(hits, func(a, b clause) int { return order(a["sort"].([]any), b["sort"].([]any)) })
	if size, ok := b["size"].(float64); ok {
		hits = hits[:min(int(size), len(hits))]
	}
	Expect(json.NewEncoder(w).Encode(clause{"hits": clause{"hits": hits}, "_shards": shards})).To(Succeed())
}

var _ = Describe("full trace export", func() {
	It("groups each trace's spans across batches", func() {
		at := time.Now().Add(-time.Minute)
		index := &jaegerIndex{mapping: mappingOf(nestedTags), docs: []map[string]any{jaegerSpan("a", "1", "", "web", at), jaegerSpan("b", "2", "", "web", at), jaegerSpan("a", "3", "1", "db", at)}}
		for i := 0; i < firstBatch; i++ {
			index.docs = append(index.docs, jaegerSpan("a", fmt.Sprintf("more-%04d", i), "1", "db", at))
		}
		w := httptest.NewRecorder()
		handler := Handler(jaegerService(index, nil), "search")
		first := httptest.NewRecorder()
		handler.ServeHTTP(first, httptest.NewRequest("GET", "/?format=jaeger&index=traces-*&limit=1", nil))
		Expect(first.Code).To(Equal(200), first.Body.String())
		var page SearchResult
		Expect(json.Unmarshal(first.Body.Bytes(), &page)).To(Succeed())
		Expect(page.NextToken).NotTo(BeEmpty())
		handler.ServeHTTP(w, httptest.NewRequest("GET", "/?format=jaeger&index=traces-*&limit=1&scope=all&__export=json", nil))
		Expect(w.Code).To(Equal(200), w.Body.String())
		var rows []Summary
		Expect(json.Unmarshal(w.Body.Bytes(), &rows)).To(Succeed())
		Expect(listedIDs(rows)).To(Equal([]string{"a", "b"}))
		Expect(rows[0].SpanCount).To(Equal(firstBatch + 2))
		last := httptest.NewRecorder()
		handler.ServeHTTP(last, httptest.NewRequest("GET", "/?continuationToken="+page.NextToken, nil))
		Expect(last.Code).To(Equal(200), last.Body.String())
		var remaining SearchResult
		Expect(json.Unmarshal(last.Body.Bytes(), &remaining)).To(Succeed())
		Expect(listedIDs(append(page.Traces, remaining.Traces...))).To(Equal(listedIDs(rows)))
		Expect(remaining.NextToken).To(BeEmpty())
	})

	It("reads only the spans of the traces it exports", func() {
		at := time.Now().Add(-time.Minute)
		index := &jaegerIndex{mapping: mappingOf(nestedTags), docs: []map[string]any{jaegerSpan("wanted", "1", "", "web", at), jaegerSpan("yesterday", "2", "", "web", at.Add(-20*time.Hour))}}
		w := httptest.NewRecorder()
		Handler(jaegerService(index, nil), "search").ServeHTTP(w, httptest.NewRequest("GET", "/?format=jaeger&index=traces-*&lookback=1h&scope=all&__export=json", nil))
		Expect(w.Code).To(Equal(200), w.Body.String())
		var rows []Summary
		Expect(json.Unmarshal(w.Body.Bytes(), &rows)).To(Succeed())
		Expect(listedIDs(rows)).To(Equal([]string{"wanted"}))
		Expect(readTraces(index)).To(HaveExactElements("wanted"))
	})
})
