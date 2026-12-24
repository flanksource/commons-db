package providers

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/logs/opensearch"
	"github.com/flanksource/commons-db/otel/span/layout"
	"github.com/flanksource/commons-db/query"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Canonical status options", func() {
	It("offers unset for missing source values without claiming native bucket counts", func() {
		resolved := layout.Definition{Fields: map[string]layout.Field{"status": {Source: "tag.error", Type: "boolean", Values: map[string]any{"unset": false, "error": true}}}}
		options, total, err := lookupCanonicalFilterValues(context.New(), nil, openSearchValuesSource{}, query.FilterValueSearch{Binding: query.ColumnFilterBinding{Field: "status"}, Search: "un"}, &resolved)
		Expect(err).NotTo(HaveOccurred())
		Expect(options).To(Equal([]query.FilterOption{{Value: "unset"}}))
		Expect(total).To(Equal(&query.Total{Value: 1, Exact: true}))
	})
})

var _ = Describe("Canonical values kept in a field and a nested list", func() {
	It("totals more values than the limit lets it list", func() {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer GinkgoRecover()
			body, err := io.ReadAll(r.Body)
			Expect(err).NotTo(HaveOccurred())
			answer, wrap := `{"value":3}`, `%s`
			values := `{"buckets":[{"key":"a","doc_count":3},{"key":"b","doc_count":2}]}`
			if strings.Contains(string(body), `"nested"`) {
				Expect(string(body)).To(ContainSubstring(`"must_not":[{"exists":{"field":"tag.plan"}}]`))
				answer, wrap = `{"value":7}`, `{"__clicky_scope":{"__clicky_scope":%s}}`
				values = `{"buckets":[{"key":"b","doc_count":2},{"key":"c","doc_count":1}]}`
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"_shards":{"total":1,"successful":1},"hits":{"hits":[]},"aggregations":{"__clicky_total":`+wrap+`,"__clicky_values":`+wrap+`}}`, answer, values)
		}))
		DeferCleanup(server.Close)
		searcher, err := opensearch.New(context.New(), opensearch.Backend{Address: server.URL}, nil)
		Expect(err).NotTo(HaveOccurred())
		resolved := layout.Definition{
			Fields: map[string]layout.Field{"attributes.plan": {Source: "tag.plan", Type: "keyword"}},
			Nested: []layout.NestedAttributes{{Prefix: "attributes.", Path: "tags", Key: "tags.key", Value: "tags.value"}},
		}
		options, total, err := lookupCanonicalFilterValues(context.New(), searcher, openSearchValuesSource{Index: "traces-*", Body: map[string]any{}},
			query.FilterValueSearch{Binding: query.ColumnFilterBinding{Field: "attributes.plan"}, Limit: 2}, &resolved)
		Expect(err).NotTo(HaveOccurred())
		Expect(options).To(Equal([]query.FilterOption{{Value: "b", Count: 4}, {Value: "a", Count: 3}}))
		Expect(total).To(Equal(&query.Total{Value: 7}))
	})
})
