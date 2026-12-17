package showplan

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Showplan diagnostics", func() {
	const start = "<ShowPlanXML><BatchSequence><Batch><Statements>"
	const end = "</Statements></Batch></BatchSequence></ShowPlanXML>"

	It("keeps both conditional branches in document order", func() {
		plan, err := ParsePlan(start + `<StmtCond><Then><Statements><StmtSimple StatementText="a"><QueryPlan/></StmtSimple></Statements></Then>
			<Else><Statements><StmtSimple StatementText="b"><QueryPlan/></StmtSimple></Statements></Else></StmtCond>
			<StmtSimple StatementText="c"><QueryPlan/></StmtSimple>` + end)
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Statements).To(HaveExactElements(HaveField("Text", "a"), HaveField("Text", "b"), HaveField("Text", "c")))
	})

	It("accepts textual and numeric Parallel flags", func() {
		plan, err := ParsePlan(start + `<StmtSimple><QueryPlan><RelOp Parallel="true"><NestedLoops>
			<RelOp Parallel="false"/><RelOp Parallel="1"/></NestedLoops></RelOp></QueryPlan></StmtSimple>` + end)
		Expect(err).NotTo(HaveOccurred())
		root := plan.Statements[0].Root
		Expect(root.Estimate.Parallel).To(BeTrue())
		Expect(root.Children).To(HaveExactElements(HaveField("Estimate.Parallel", false), HaveField("Estimate.Parallel", true)))
	})

	It("reads warning attributes", func() {
		plan, err := ParsePlan(start + `<StmtSimple><QueryPlan><Warnings NoJoinPredicate="true" UnmatchedIndexes="1"/></QueryPlan></StmtSimple>` + end)
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Statements[0].Warnings).To(Equal([]PlanWarning{{Kind: "NoJoinPredicate"}, {Kind: "UnmatchedIndexes"}}))
	})

	It("distinguishes indexes by database and ignores impact", func() {
		idx := MissingIndex{Database: "db1", Table: "t", Impact: 50}
		d := PlanDiagnostic{Index: &idx}
		key := d.Fix("").Key
		idx.Impact = 70
		Expect(d.Fix("").Key).To(Equal(key))
		idx.Database = "db2"
		Expect(d.Fix("").Key).NotTo(Equal(key))
	})

	It("respects punctuation in bracketed identifiers", func() {
		c := parseImplicitConvert("Seek Plan: CONVERT_IMPLICIT(int,[db].[dbo].[T].[a),b],0)=[@p1]")
		Expect([]string{c.Column, c.Parameter()}).To(Equal([]string{"a),b", "@p1"}))
	})

	It("truncates and pads UTF-8 labels at whole characters", func() {
		Expect(truncate("abétail", 4)).To(Equal("abé…"))
		Expect(padRight("abé", 4)).To(Equal("abé "))
	})

	It("compares serial estimates and actuals across the same number of executions", func() {
		op := PlanOperator{Object: "items", Estimate: PlanEstimates{Rows: 2}, Actual: &PlanActuals{Rows: 200, Executions: 100}}
		Expect(operatorDiagnostics(&op)).To(BeEmpty())
		op.Actual.Rows = 20000
		Expect(operatorDiagnostics(&op)[0].Estimate).To(Equal(&RowEstimate{Estimated: 200, Actual: 20000, Factor: 100}))
	})
})
