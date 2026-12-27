package providers_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"

	"github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/inspect/opensearch/opensearchtest"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/query"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// crowdedCluster holds rows documents but too few search contexts for a
// snapshot: it opens one on some of the shards, or on none when full.
type crowdedCluster struct {
	*httptest.Server
	rows, missing    int
	full             bool
	snapshots, freed int
	after            []any
}

func newCrowdedCluster(rows int, full bool) *crowdedCluster {
	cluster := &crowdedCluster{rows: rows, full: full}
	refuse := func(w http.ResponseWriter, kind string) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = fmt.Fprintf(w, `{"status":429,"error":{"type":"rejected_execution_exception","reason":"Trying to create too many %s contexts. Must be less than or equal to: [300]."}}`, kind)
	}
	cluster.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer GinkgoRecover()
		if opensearchtest.ServeNewestIndex(w, r) || r.Method == http.MethodHead {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodDelete:
			cluster.freed++
			_, _ = fmt.Fprint(w, `{"succeeded":true,"num_freed":300}`)
			return
		case strings.HasSuffix(r.URL.Path, "/_field_caps"):
			_, _ = fmt.Fprint(w, `{"fields":{"seq":{"long":{"searchable":true,"aggregatable":true}}}}`)
			return
		case strings.HasSuffix(r.URL.Path, "/point_in_time"):
			cluster.snapshots++
			if full {
				refuse(w, "Point In Time")
				return
			}
			_, _ = fmt.Fprint(w, `{"pit_id":"pit-1","_shards":{"total":440,"successful":300,"failed":140}}`)
			return
		case r.URL.Query().Has("scroll"):
			cluster.snapshots++
			if full {
				refuse(w, "scroll")
				return
			}
			_, _ = fmt.Fprint(w, `{"_scroll_id":"scroll-1","_shards":{"total":440,"successful":300,"failed":140},"hits":{"hits":[{"_id":"0","_source":{"seq":0},"sort":[0]}]}}`)
			return
		}
		var body struct {
			After []any          `json:"search_after"`
			PIT   map[string]any `json:"pit"`
		}
		Expect(json.NewDecoder(r.Body).Decode(&body)).To(Succeed())
		Expect(body.PIT).To(BeNil())
		Expect(r.URL.Path).To(ContainSubstring("logs"), "a search outside a snapshot names its index")
		next := 0
		if len(body.After) > 0 {
			cluster.after = append(cluster.after, body.After[0])
			next = int(body.After[0].(float64)) + 1
		}
		size, err := strconv.Atoi(r.URL.Query().Get("size"))
		Expect(err).NotTo(HaveOccurred())
		hits := []string{}
		for ; next < rows && len(hits) < size; next++ {
			hits = append(hits, fmt.Sprintf(`{"_id":"%d","_source":{"seq":%d},"sort":[%d]}`, next, next, next))
		}
		_, _ = fmt.Fprintf(w, `{"_shards":{"total":440,"successful":%d,"failed":%d},"hits":{"total":{"value":%d,"relation":"eq"},"hits":[%s]}}`, 440-cluster.missing, cluster.missing, rows, strings.Join(hits, ","))
	}))
	DeferCleanup(cluster.Close)
	return cluster
}

func (c *crowdedCluster) profile(mode string, order query.Order) query.Profile {
	threshold := 0
	return query.Profile{
		Name: "crowded", Order: order, Columns: []query.ColumnDef{{Name: "seq"}},
		Provider: query.ProviderConfig{Type: "opensearch", Options: map[string]any{
			"address": c.URL, "index": "logs-*", "pagingMode": mode, "pagingThreshold": threshold,
		}},
		Query: `{"query":{"match_all":{}}}`,
	}
}

func readSequence(profile query.Profile, page query.PageRequest) ([]int, []query.Page, error) {
	var got []int
	var pages []query.Page
	for current, err := range query.ExecutePages(context.New(), profile, page) {
		if err != nil {
			return got, pages, err
		}
		for _, row := range current.Rows {
			seq, err := strconv.Atoi(fmt.Sprint(row["seq"]))
			Expect(err).NotTo(HaveOccurred(), "%v", row)
			got = append(got, seq)
		}
		pages = append(pages, current)
	}
	return got, pages, nil
}

var _ = Describe("OpenSearch without room for a snapshot", func() {
	order := query.Order{{Column: "seq", Unique: true}}

	DescribeTable("reads every row by its sort keys instead", func(mode string, full bool) {
		cluster := newCrowdedCluster(5, full)
		got, _, err := readSequence(cluster.profile(mode, order), query.PageRequest{Limit: 2, ReadAll: true})
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(Equal([]int{0, 1, 2, 3, 4}))
		Expect(cluster.snapshots).To(Equal(1), "a refusal for want of contexts is not retried")
		Expect(cluster.freed == 1).To(Equal(!full), "a snapshot of some shards is released")
	},
		Entry("a scroll on some shards", models.OpenSearchPagingModeScroll, false),
		Entry("a scroll on none", models.OpenSearchPagingModeScroll, true),
		Entry("a point in time on some shards", models.OpenSearchPagingModePIT, false),
		Entry("a point in time on none", models.OpenSearchPagingModePIT, true),
	)

	DescribeTable("resumes from a cursor without asking for a snapshot again", func(mode string) {
		cluster := newCrowdedCluster(5, false)
		profile := cluster.profile(mode, order)
		var first query.Page
		for page, err := range query.ExecutePages(context.New(), profile, query.PageRequest{Limit: 2}) {
			Expect(err).NotTo(HaveOccurred())
			first = page
			break
		}
		Expect(first.Next).NotTo(BeEmpty())
		got, _, err := readSequence(profile, query.PageRequest{Limit: 2, Cursor: first.Next})
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(Equal([]int{2, 3, 4}))
		Expect(cluster.snapshots).To(Equal(1))
	},
		Entry("scroll", models.OpenSearchPagingModeScroll),
		Entry("point in time", models.OpenSearchPagingModePIT),
	)

	It("fails rather than leave out the rows of shards that do not answer", func() {
		cluster := newCrowdedCluster(5, false)
		cluster.missing = 3
		_, _, err := readSequence(cluster.profile(models.OpenSearchPagingModeScroll, order), query.PageRequest{Limit: 2, ReadAll: true})
		Expect(err).To(MatchError(ContainSubstring("437 of 440 shards")))
	})
})
