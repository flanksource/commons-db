package comments

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("snapshot publication", func() {
	It("retains the newest snapshot across delayed completions", func(ctx SpecContext) {
		s := &stream{branchState: &branchState{}}
		s.current.Store(&snapshot{sha: "two"})
		s.publish(ctx, "two", &snapshot{sha: "three"})
		s.publish(ctx, "base", &snapshot{sha: "one"})
		s.publish(ctx, "one", &snapshot{sha: "two"})
		Expect(s.current.Load().sha).To(Equal("three"))
	})
})
