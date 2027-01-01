package projections

import (
	"os"

	"github.com/flanksource/commons-db/context"
	"github.com/goccy/go-yaml"
	ginkgo "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const alertRows = `printf '%s' '[
  {"repository":"api","severity":"high","days":3,"state":"open"},
  {"repository":"api","severity":"high","days":9,"state":"open"},
  {"repository":"web","severity":"low","days":4,"state":"open"},
  {"repository":"web","severity":"high","days":1,"state":"dismissed"}
]'`

const bySeverity = `let groups = {}
for alert in rows {
  let key = alert.severity
  groups[key] = {
    "id": key,
    "open": groups[?key].open.orValue(0) + 1,
    "oldest": math.greatest([groups[?key].oldest.orValue(0.0), alert.days]),
  }
}
let result = []
for key, group in groups {
  result = result + [group]
}
return result
`

var _ = ginkgo.Describe("Projection scripts and transforms", func() {
	ginkgo.It("evaluates a script in a mapping", func() {
		dir := ginkgo.GinkgoT().TempDir()
		target := writeProjectionTestFile(dir, "target.yaml", "entries: [{id: api}]\n")
		p := mappedProjection(dir, `printf '%s' '{"id":"api","days":[3,9,4]}'`)
		p.Spec.Set = map[string]ProjectionSet{"$.total": {Value: "let total = 0.0\nfor day in source.days {\n  total += day\n}\nreturn total"}}

		_, err := Apply(context.New(), []Projection{p}, Options{})

		Expect(err).NotTo(HaveOccurred())
		Expect(projectionEntriesIn(target)).To(Equal([]any{map[string]any{"id": "api", "total": uint64(16)}}))
	})

	ginkgo.It("reports a script error at its line without running the source", func() {
		dir := ginkgo.GinkgoT().TempDir()
		writeProjectionTestFile(dir, "target.yaml", "entries: []\n")
		p := mappedProjection(dir, "exit 1")
		p.Spec.Set = map[string]ProjectionSet{"$.id": {Value: "let total = 0\ntotal = missing_function(1)\nreturn total"}}

		_, err := Verify([]Projection{p})

		Expect(err).To(MatchError(And(ContainSubstring(`spec.set["$.id"].value`), ContainSubstring("line 2"), ContainSubstring("missing_function"))))
	})

	ginkgo.It("groups the rows that pass where into new source rows", func() {
		dir := ginkgo.GinkgoT().TempDir()
		target := writeProjectionTestFile(dir, "target.yaml", "entries: [{id: high, owner: kept}]\n")
		p := mappedProjection(dir, alertRows)
		p.Spec.Source.Where = `source.state == "open"`
		p.Spec.Source.Transform = bySeverity
		p.Spec.Set = map[string]ProjectionSet{"$.id": {Value: "source.id"}, "$.open": {Value: "source.open"}, "$.oldest": {Value: "source.oldest"}}

		results, err := Apply(context.New(), []Projection{p}, Options{})

		Expect(err).NotTo(HaveOccurred())
		Expect(results).To(HaveLen(1))
		Expect([]int{results[0].Sources, results[0].Filtered, results[0].Transformed, results[0].Matched}).To(Equal([]int{4, 1, 2, 1}))
		Expect(results[0].Created).To(Equal([]string{"low"}))
		Expect(projectionEntriesIn(target)).To(Equal([]any{
			map[string]any{"id": "high", "owner": "kept", "open": uint64(2), "oldest": uint64(9)},
			map[string]any{"id": "low", "open": uint64(1), "oldest": uint64(4)},
		}))
	})

	ginkgo.It("returns the transformed rows from Run, and one object as one row", func() {
		p := execProjection(alertRows)
		p.Spec.Source.Transform = `{"id": context.name, "total": rows.size()}`

		results, err := Run(context.New(), []Projection{p}, Options{Context: map[string]any{"name": "estate"}})

		Expect(err).NotTo(HaveOccurred())
		Expect(results[0].Items).To(Equal([]map[string]any{{"id": "estate", "total": float64(4)}}))
	})

	ginkgo.It("runs the transform over no rows", func() {
		p := execProjection("printf '[]'")
		p.Spec.Source.Transform = `{"total": rows.size()}`

		results, err := Run(context.New(), []Projection{p}, Options{})

		Expect(err).NotTo(HaveOccurred())
		Expect(results[0].Items).To(Equal([]map[string]any{{"total": float64(0)}}))
	})

	ginkgo.DescribeTable("refuses a transform that does not return rows",
		func(transform, message string) {
			p := execProjection(alertRows)
			p.Spec.Source.Transform = transform

			_, err := Run(context.New(), []Projection{p}, Options{})

			Expect(err).To(MatchError(And(ContainSubstring("spec.source.transform"), ContainSubstring(message))))
		},
		ginkgo.Entry("a number", "rows.size()", "expected JSON object or array of objects"),
		ginkgo.Entry("null", "null", "expected JSON object or array of objects"),
		ginkgo.Entry("a list of strings", "rows.map(r, r.severity)", "source row 0 is string"),
		ginkgo.Entry("a syntax error", "for row in {", "line 1"),
	)

	ginkgo.It("gives exec scripts, URLs and profile params gomplate's functions", func() {
		rendered, err := Run(context.New(), []Projection{execProjection(`printf '%s' {{shellQuote (toJSON (dict "id" (toUpper .context.name)))}}`)}, Options{Context: map[string]any{"name": "it's"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(rendered[0].Items).To(Equal([]map[string]any{{"id": "IT'S"}}))

		url, err := parseProjectionURLTemplate("https://example.com/{{.id | toLower}}")
		Expect(err).NotTo(HaveOccurred())
		Expect(renderProjectionURL(url, map[string]any{"id": "API"})).To(Equal("https://example.com/api"))

		params, err := parseProfileParams(map[string]string{"name": "{{.context.name | toLower}}"})
		Expect(err).NotTo(HaveOccurred())
		Expect(params).To(HaveKey("name"))
	})
})

func projectionEntriesIn(path string) []any {
	body, err := os.ReadFile(path)
	Expect(err).NotTo(HaveOccurred())
	var document map[string]any
	Expect(yaml.Unmarshal(body, &document)).To(Succeed())
	return document["entries"].([]any)
}
