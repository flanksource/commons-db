package projections

import (
	"os"
	"path/filepath"

	"github.com/flanksource/commons-db/context"
	ginkgo "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = ginkgo.Describe("numbers a projection writes", func() {
	ginkgo.It("filters and matches whole scores on re-apply without rewriting them", func() {
		dir := ginkgo.GinkgoT().TempDir()
		target := writeProjectionTestFile(dir, "target.yaml", "entries:\n  - id: api\n    name: api\n    score: 6.5\n")
		p := mappedProjection(dir, `printf '%s' '{"id":"api","name":"api","score":7}'`)
		p.Spec.Target.Filter = "target.score + 0.5 > 0.0"
		p.Spec.Match = []string{"source.id == target.id && target.score + 0.5 >= source.score"}
		p.Spec.Set["$.score"] = ProjectionSet{Value: "source.score"}
		_, err := Apply(context.New(), []Projection{p}, Options{})
		Expect(err).NotTo(HaveOccurred())
		body, err := os.ReadFile(target)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(body)).To(ContainSubstring("score: 7\n"))

		results, err := Apply(context.New(), []Projection{p}, Options{})
		Expect(err).NotTo(HaveOccurred())
		Expect(results[0].Matched).To(Equal(1))
		Expect(results[0].Changed).To(BeEmpty())
	})

	ginkgo.DescribeTable("read as they came from the source", func(value, written string) {
		dir := ginkgo.GinkgoT().TempDir()
		target := writeProjectionTestFile(dir, "target.yaml", "entries:\n  - id: api\n    name: api\n")
		p := mappedProjection(dir, `printf '%s' '{"id":"api","name":"api","score":`+value+`}'`)
		p.manifest = filepath.Join(dir, "projection.yaml")
		p.Spec.Set["$.checks"] = ProjectionSet{Value: `[{"score": source.score}]`, Strategy: "replaceMatching", Match: "true"}
		p.Spec.Set["$.score"] = ProjectionSet{Value: "source.score"}
		_, err := Apply(context.New(), []Projection{p}, Options{})
		Expect(err).ToNot(HaveOccurred())
		body, err := os.ReadFile(target)
		Expect(err).ToNot(HaveOccurred())
		Expect(string(body)).To(And(ContainSubstring("- score: "+written+"\n"), ContainSubstring("    score: "+written+"\n")))
	},
		ginkgo.Entry("whole", "7", "7"),
		ginkgo.Entry("zero", "0", "0"),
		ginkgo.Entry("fractional", "7.5", "7.5"),
		ginkgo.Entry("large", "9007199254740991", "9007199254740991"),
	)
})
