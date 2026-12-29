package projections

import (
	"os"
	"path/filepath"

	"github.com/flanksource/commons-db/context"
	ginkgo "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = ginkgo.Describe("numbers a projection writes", func() {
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
