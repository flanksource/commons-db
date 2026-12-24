package opensearch

import (
	"encoding/json"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/context"
)

var _ = Describe("A document's log field", func() {
	DescribeTable("is the severity as text, and labels as an ECS object",
		func(log any, severity string, labels map[string]string) {
			result := (&Searcher{}).ParseResponse(context.New(), Response{Hits: HitsInfo{Hits: []SearchHit{
				{ID: "hit", Source: map[string]any{"message": "started", "log": log}},
			}}})
			Expect(result.Logs).To(HaveLen(1))
			Expect(result.Logs[0].Severity).To(Equal(severity))
			Expect(result.Logs[0].Labels).To(Equal(labels))
		},
		Entry("text", "info", "info", nil),
		Entry("an ECS object", map[string]any{"level": "warn", "logger": "app.main"}, "",
			map[string]string{"log.level": "warn", "log.logger": "app.main"}),
	)
})

var _ = Describe("Raw span hit numbers", func() {
	It("preserves nanoseconds in source, returned fields and paging keys", func() {
		var hit SearchHit
		Expect(json.Unmarshal([]byte(`{"_id":"span","_source":{"clock":1793613600000000123},"fields":{"clock":[1793613600000000123]},"sort":[1793613600000000123]}`), &hit)).To(Succeed())
		Expect(hit.Source["clock"]).To(Equal(int64(1793613600000000123)))
		Expect(hit.Fields["clock"]).To(Equal([]any{int64(1793613600000000123)}))
		Expect(hit.Sort).To(Equal([]any{int64(1793613600000000123)}))
	})
})
