package searchactivity_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	opensearch "github.com/opensearch-project/opensearch-go/v2"

	"github.com/flanksource/commons-db/query/searchactivity"
)

const opaqueID = "commons-db-query-walk-1"

// tasksBody is a group_by=none task list: the coordinating search of the walk
// on n1, its shard-level child on n2, and somebody else's search on n3.
const tasksBody = `{"tasks":[
 {"node":"n1","id":11,"type":"transport","action":"indices:data/read/search","description":"indices[logs-*], search_type[QUERY_THEN_FETCH]",
  "start_time_in_millis":1764500000000,"running_time_in_nanos":1500000000,"cancellable":true,"cancelled":false,
  "headers":{"X-Opaque-Id":"commons-db-query-walk-1"},
  "resource_stats":{"total":{"cpu_time_in_nanos":2000000,"memory_in_bytes":1024}}},
 {"node":"n2","id":7,"type":"transport","action":"indices:data/read/search[phase/query]","description":"shardId[[logs-1][0]]",
  "start_time_in_millis":1764500000100,"running_time_in_nanos":900000000,"cancellable":true,"cancelled":false,"parent_task_id":"n1:11",
  "headers":{"X-Opaque-Id":"commons-db-query-walk-1"},
  "resource_stats":{"total":{"cpu_time_in_nanos":3000000,"memory_in_bytes":2048}}},
 {"node":"n3","id":5,"type":"transport","action":"indices:data/read/search","description":"someone else",
  "start_time_in_millis":1764500000000,"running_time_in_nanos":5,"cancellable":true,"cancelled":false,
  "headers":{"X-Opaque-Id":"another-client"}}
]}`

const healthBody = `{"cluster_name":"logs-prod","status":"yellow","active_shards_percent_as_number":87.5,
 "unassigned_shards":3,"relocating_shards":1,"number_of_pending_tasks":2}`

const nodesBody = `{"nodes":{
 "n1":{"jvm":{"mem":{"heap_used_percent":40}},"os":{"cpu":{"percent":10}},"thread_pool":{"search":{"active":2,"queue":0,"rejected":1}}},
 "n2":{"jvm":{"mem":{"heap_used_percent":75}},"os":{"cpu":{"percent":30}},"thread_pool":{"search":{"active":1,"queue":4,"rejected":0}}}
}}`

// clusterStub answers the three reads a sample takes and records the paths
// it was asked for.
type clusterStub struct {
	mu          sync.Mutex
	paths       []string
	tasks       string
	groupBy     string
	healthFails bool
}

func (s *clusterStub) serve() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.paths = append(s.paths, r.URL.Path)
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/_tasks":
			s.mu.Lock()
			s.groupBy = r.URL.Query().Get("group_by")
			s.mu.Unlock()
			_, _ = fmt.Fprint(w, s.tasks)
		case r.URL.Path == "/_cluster/health" && s.healthFails:
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = fmt.Fprint(w, `{"error":"master_not_discovered_exception"}`)
		case r.URL.Path == "/_cluster/health":
			_, _ = fmt.Fprint(w, healthBody)
		case strings.HasPrefix(r.URL.Path, "/_nodes/"):
			_, _ = fmt.Fprint(w, nodesBody)
		default:
			http.Error(w, "unexpected "+r.URL.Path, http.StatusNotFound)
		}
	}))
}

func clientFor(server *httptest.Server) *opensearch.Client {
	client, err := opensearch.NewClient(opensearch.Config{Addresses: []string{server.URL}})
	Expect(err).NotTo(HaveOccurred())
	return client
}

func ptr[T any](value T) *T { return &value }

var _ = Describe("Read", func() {
	progress := searchactivity.SearchProgress{Pages: 3, RowsRead: 300, TotalHits: ptr(int64(1200)), TotalRelation: "eq"}

	read := func(stub *clusterStub) (searchactivity.Sample, error) {
		server := stub.serve()
		DeferCleanup(server.Close)
		return searchactivity.Read(context.Background(), clientFor(server), searchactivity.Filter{OpaqueID: opaqueID, Progress: progress})
	}

	It("reports the walk's coordinating task, its summed cost, the cluster and the worst of its nodes", func() {
		stub := &clusterStub{tasks: tasksBody}
		sample, err := read(stub)
		Expect(err).NotTo(HaveOccurred())

		Expect(sample.SampledAt).To(BeTemporally("~", time.Now(), time.Minute))
		sample.SampledAt = time.Time{}
		Expect(sample).To(Equal(searchactivity.Sample{
			Engine: searchactivity.EngineOpenSearch, State: searchactivity.StateRunning, QueryID: opaqueID,
			TaskID: "n1:11", Node: "n1", Action: "indices:data/read/search",
			Description: "indices[logs-*], search_type[QUERY_THEN_FETCH]",
			StartedAt:   time.UnixMilli(1764500000000).UTC(), ElapsedMs: 1500, Cancellable: true,
			CPUMs: ptr(5.0), MemoryBytes: ptr(int64(3072)),
			Cluster: "logs-prod", Status: "yellow", ActiveShardsPercent: 87.5,
			UnassignedShards: 3, RelocatingShards: 1, PendingTasks: 2,
			HeapPercent: ptr(75.0), CPUPercent: ptr(30.0),
			SearchActive: ptr(int64(2)), SearchQueue: ptr(int64(4)), SearchRejected: ptr(int64(1)),
			SearchProgress: searchactivity.SearchProgress{
				Pages: 3, RowsRead: 300, TotalHits: ptr(int64(1200)), TotalRelation: "eq", PercentComplete: ptr(25.0),
			},
		}))
		Expect(stub.groupBy).To(Equal("none"))
		Expect(stub.paths).To(Equal([]string{"/_tasks", "/_cluster/health", "/_nodes/n1,n2/stats/jvm,os,thread_pool"}))
	})

	It("reports a walk with no running task as between pages, with the data nodes' pressure", func() {
		stub := &clusterStub{tasks: `{"tasks":[]}`}
		sample, err := read(stub)
		Expect(err).NotTo(HaveOccurred())

		Expect([]any{sample.State, sample.TaskID, sample.CPUMs, sample.Cluster, *sample.HeapPercent}).
			To(Equal([]any{searchactivity.StateBetweenPages, "", (*float64)(nil), "logs-prod", 75.0}))
		Expect(stub.paths).To(ContainElement("/_nodes/data:true/stats/jvm,os,thread_pool"))
	})

	It("fails the sample when the cluster health read fails", func() {
		_, err := read(&clusterStub{tasks: tasksBody, healthFails: true})
		Expect(err).To(MatchError(ContainSubstring("cluster health")))
	})

	DescribeTable("states progress as a percentage only of an exact, non-zero total",
		func(progress searchactivity.SearchProgress, want *float64) {
			Expect(progress.Derive().PercentComplete).To(Equal(want))
		},
		Entry("exact total", searchactivity.SearchProgress{RowsRead: 50, TotalHits: ptr(int64(200)), TotalRelation: "eq"}, ptr(25.0)),
		Entry("lower bound", searchactivity.SearchProgress{RowsRead: 50, TotalHits: ptr(int64(200)), TotalRelation: "gte"}, nil),
		Entry("empty index", searchactivity.SearchProgress{TotalHits: ptr(int64(0)), TotalRelation: "eq"}, nil),
		Entry("more read than counted", searchactivity.SearchProgress{RowsRead: 300, TotalHits: ptr(int64(200)), TotalRelation: "eq"}, ptr(100.0)),
	)
})
