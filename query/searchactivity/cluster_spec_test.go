package searchactivity_test

import (
	"context"

	"github.com/flanksource/commons-db/query/searchactivity"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("ReadCluster", func() {
	It("groups by task ancestry even when coordinators share an opaque ID or lack one", func() {
		stub := &clusterStub{tasks: `{"tasks":[
			{"node":"n2","id":1,"parent_task_id":"n1:1","resource_stats":{"total":{"cpu_time_in_nanos":2000000}}},
			{"node":"n1","id":1,"running_time_in_nanos":5000000},
			{"node":"n1","id":2,"headers":{"X-Opaque-Id":"shared"}},
			{"node":"n2","id":2,"headers":{"X-Opaque-Id":"shared"}}
		]}`}
		server := stub.serve()
		DeferCleanup(server.Close)
		cluster, err := searchactivity.ReadCluster(context.Background(), clientFor(server))
		Expect(err).NotTo(HaveOccurred())
		Expect(cluster.Searches).To(ConsistOf(
			And(HaveField("TaskID", "n1:1"), HaveField("QueryID", ""), HaveField("CPUMs", Equal(ptr(2.0)))),
			And(HaveField("TaskID", "n1:2"), HaveField("QueryID", "shared")),
			And(HaveField("TaskID", "n2:2"), HaveField("QueryID", "shared")),
		))
		Expect(cluster.Summary).To(And(HaveField("Cluster", "logs-prod"), HaveField("SearchQueue", Equal(ptr(int64(4))))))
	})

	It("keeps health on an idle cluster", func() {
		server := (&clusterStub{tasks: `{"tasks":[]}`}).serve()
		DeferCleanup(server.Close)
		cluster, err := searchactivity.ReadCluster(context.Background(), clientFor(server))
		Expect(err).NotTo(HaveOccurred())
		Expect(cluster.Searches).To(BeEmpty())
		Expect(cluster.Summary.Status).To(Equal("yellow"))
	})

	It("surfaces partial task responses", func() {
		server := (&clusterStub{tasks: `{"tasks":[],"node_failures":[{"type":"failed_node_exception"}]}`}).serve()
		DeferCleanup(server.Close)
		_, err := searchactivity.ReadCluster(context.Background(), clientFor(server))
		Expect(err).To(MatchError(ContainSubstring("partial")))
	})
})
