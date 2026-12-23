package providers_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"

	context "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/inspect/opensearch/opensearchtest"
	"github.com/flanksource/commons-db/query"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// textLogsMapping is a log index written with OpenSearch's dynamic mapping:
// strings are text with a keyword beside them, except the message.
var textLogsMapping = map[string]string{
	"@timestamp": "date", "namespace": "text", "namespace.keyword": "keyword",
	"container": "text", "container.keyword": "keyword", "level": "keyword", "note": "text",
}

// fieldsServer serves mapping and records each search body it is sent.
func fieldsServer(mapping map[string]string, bodies *[]map[string]any) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer GinkgoRecover()
		if r.Method == http.MethodHead || opensearchtest.ServeNewestIndex(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/_field_caps") {
			fields := map[string]any{}
			for _, name := range strings.Split(r.URL.Query().Get("fields"), ",") {
				if fieldType, ok := mapping[name]; ok {
					fields[name] = map[string]any{fieldType: map[string]any{"searchable": true, "aggregatable": fieldType != "text"}}
				}
			}
			Expect(json.NewEncoder(w).Encode(map[string]any{"fields": fields})).To(Succeed())
			return
		}
		if strings.Contains(r.URL.Path, "/_search/point_in_time") {
			_, _ = fmt.Fprint(w, `{"pit_id":"pit-1","creation_time":1,"pits":[]}`)
			return
		}
		raw, err := io.ReadAll(r.Body)
		Expect(err).NotTo(HaveOccurred())
		body := map[string]any{}
		Expect(json.Unmarshal(raw, &body)).To(Succeed())
		*bodies = append(*bodies, body)
		_, _ = fmt.Fprint(w, `{"hits":{"total":{"value":0,"relation":"eq"},"hits":[]},"aggregations":{
			"__clicky_values":{"buckets":[{"key":"cycle","doc_count":3}]},"__clicky_total":{"value":1}}}`)
	}))
}

func clause(op, field string, value any) map[string]any {
	return map[string]any{op: map[string]any{field: value}}
}

var _ = Describe("opensearch exact fields", func() {
	var bodies []map[string]any
	var profile query.Profile
	mapping := textLogsMapping

	JustBeforeEach(func() {
		bodies = nil
		server := fieldsServer(mapping, &bodies)
		DeferCleanup(server.Close)
		profile = openSearchProfile(server.URL, map[string]any{"search": map[string]any{
			"sort": []any{map[string]any{"field": "container", "order": "asc"}},
			"query": map[string]any{"op": "bool", "conditions": []any{
				map[string]any{"op": "term", "field": "namespace", "value": "tenant-a"},
				map[string]any{"op": "wildcard", "field": "container", "value": "cy*"},
				map[string]any{"op": "match", "field": "note", "value": "timeout"},
				map[string]any{"op": "term", "field": "level", "value": "ERROR"},
			}},
		}})
		profile.Columns = []query.ColumnDef{{Name: "container"}, {Name: "level"}, {Name: "note"}}
	})

	filters := func(body map[string]any) []any {
		return body["query"].(map[string]any)["bool"].(map[string]any)["filter"].([]any)
	}

	It("compares and sorts whole values on the keyword beside a text field", func() {
		_, err := query.Execute(context.New(), profile, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(bodies).To(HaveLen(1))
		Expect(filters(bodies[0])).To(Equal([]any{
			clause("term", "namespace.keyword", "tenant-a"),
			clause("wildcard", "container.keyword", "cy*"),
			clause("match", "note", "timeout"),
			clause("term", "level", "ERROR"),
		}))
		Expect(bodies[0]["sort"]).To(Equal([]any{
			map[string]any{"container.keyword": map[string]any{"order": "asc"}},
			map[string]any{"_id": map[string]any{"order": "asc"}},
		}))
	})

	It("applies column filters to the same fields, and matches plain text as any of the phrases", func() {
		_, err := query.Execute(context.New(), profile, map[string]any{
			"filter.container": "cycle,!ses", "filter.note": "out of memory,timed out",
		})
		Expect(err).NotTo(HaveOccurred())
		selected := bodies[0]["query"].(map[string]any)["bool"].(map[string]any)
		Expect(selected["filter"]).To(ContainElements(
			clause("terms", "container.keyword", []any{"cycle"}),
			map[string]any{"bool": map[string]any{
				"should":               []any{clause("match_phrase", "note", "out of memory"), clause("match_phrase", "note", "timed out")},
				"minimum_should_match": 1.0,
			}},
		))
		Expect(selected["must_not"]).To(Equal([]any{clause("terms", "container.keyword", []any{"ses"})}))
	})

	It("lists a text column's values from its keyword, and none for plain text", func() {
		options, _, err := query.LookupFilterValues(context.New(), query.FilterValueLookupRequest{Profile: profile, Key: "filter.container"})
		Expect(err).NotTo(HaveOccurred())
		Expect(options).To(Equal([]query.FilterOption{{Value: "cycle", Count: 3}}))
		aggregation := bodies[0]["aggregations"].(map[string]any)["__clicky_values"].(map[string]any)["terms"].(map[string]any)
		Expect(aggregation["field"]).To(Equal("container.keyword"))

		options, _, err = query.LookupFilterValues(context.New(), query.FilterValueLookupRequest{Profile: profile, Key: "filter.note"})
		Expect(err).NotTo(HaveOccurred())
		Expect(options).To(BeEmpty())
		Expect(bodies).To(HaveLen(1), "a column with nothing to list must not be aggregated")
	})

	It("drops the include a structural list param already carries", func() {
		profile.Provider.Options["search"] = map[string]any{"query": map[string]any{
			"op": "terms", "field": "namespace", "optional": true, "value": map[string]any{"param": "ns"},
		}}
		profile.Params = []query.ParamDef{{Name: "ns", Type: query.ParamTypeList, Field: "namespace"}}
		_, err := query.Execute(context.New(), profile, map[string]any{"ns": "tenant-a,!kube-system"})
		Expect(err).NotTo(HaveOccurred())
		Expect(bodies[0]["query"]).To(Equal(map[string]any{"bool": map[string]any{
			"filter":   []any{clause("terms", "namespace.keyword", []any{"tenant-a"})},
			"must_not": []any{clause("terms", "namespace.keyword", []any{"kube-system"})},
		}}))
	})

	It("leaves a hand-written query alone but resolves the filters added to it", func() {
		delete(profile.Provider.Options, "search")
		profile.Query = `{"query":{"term":{"namespace":"monitoring"}}}`
		_, err := query.Execute(context.New(), profile, map[string]any{"filter.container": "cycle"})
		Expect(err).NotTo(HaveOccurred())
		Expect(filters(bodies[0])).To(Equal([]any{
			clause("term", "namespace", "monitoring"),
			clause("terms", "container.keyword", []any{"cycle"}),
		}))
	})
})
