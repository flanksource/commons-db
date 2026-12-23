package providers

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/query"
)

var _ = Describe("metric result pages", func() {
	It("keeps every series' labels when the first series carries fewer of them", func() {
		GinkgoT().Chdir(GinkgoT().TempDir())
		series := []query.Row{
			{"__name__": "jvm_threads_peak", "pod": "oipa-0", "value": 94.0},
			{"__name__": "jvm_threads", "pod": "oipa-0", "state": "RUNNABLE", "value": 16.0},
			{"node": "node-a", "resource": "cpu", "value": 0.8},
		}
		execute := func(context.Context, query.ProviderRequest) ([]query.Row, error) { return series, nil }

		var rows []query.Row
		for page, err := range metricPages(context.New(), query.ProviderRequest{Provider: "prometheus"}, query.PageRequest{Limit: 10}, execute) {
			Expect(err).ToNot(HaveOccurred())
			rows = append(rows, page.Rows...)
		}

		Expect(rows).To(ConsistOf(
			And(HaveKeyWithValue("__name__", "jvm_threads_peak"), HaveKeyWithValue("pod", "oipa-0")),
			And(HaveKeyWithValue("__name__", "jvm_threads"), HaveKeyWithValue("state", "RUNNABLE")),
			And(HaveKeyWithValue("node", "node-a"), HaveKeyWithValue("resource", "cpu")),
		))
	})
})
