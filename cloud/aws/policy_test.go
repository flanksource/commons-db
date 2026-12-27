package aws_test

import (
	"encoding/json"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	cloudaws "github.com/flanksource/commons-db/cloud/aws"
)

var _ = Describe("PolicyDocument", func() {
	DescribeTable("reads every form that AWS allows", func(raw string, want cloudaws.PolicyStatement) {
		var policy cloudaws.PolicyDocument
		Expect(json.Unmarshal([]byte(`{"Version":"2012-10-17","Statement":`+raw+`}`), &policy)).To(Succeed())
		Expect(policy.Statement).To(Equal(cloudaws.Statements{want}))
		written, err := json.Marshal(policy)
		Expect(err).NotTo(HaveOccurred())
		var again cloudaws.PolicyDocument
		Expect(json.Unmarshal(written, &again)).To(Succeed())
		Expect(again).To(Equal(policy))
	},
		// The example answer of GetRole in the IAM API reference.
		Entry("lists", `[{"Effect":"Allow","Principal":{"Service":["ec2.amazonaws.com"]},"Action":["sts:AssumeRole"]}]`,
			cloudaws.PolicyStatement{Effect: "Allow", Principal: cloudaws.Principals{"Service": {"ec2.amazonaws.com"}}, Action: []string{"sts:AssumeRole"}}),
		// The trust policy for GitHub Actions in the IAM user guide.
		Entry("single values", `{"Effect":"Allow","Principal":{"Federated":"arn:p"},"Action":"sts:AssumeRoleWithWebIdentity","Condition":{"StringEquals":{"i:aud":"sts.amazonaws.com"},"StringLike":{"i:sub":["a","b"]}}}`,
			cloudaws.PolicyStatement{Effect: "Allow", Principal: cloudaws.Principals{"Federated": {"arn:p"}}, Action: []string{"sts:AssumeRoleWithWebIdentity"},
				Condition: cloudaws.Conditions{"StringEquals": {"i:aud": {"sts.amazonaws.com"}}, "StringLike": {"i:sub": {"a", "b"}}}}),
		Entry("everybody, and values without quotes", `[{"Effect":"Deny","Principal":"*","Action":"*","Resource":"*","Condition":{"Bool":{"aws:SecureTransport":false},"NumericLessThan":{"n":5}}}]`,
			cloudaws.PolicyStatement{Effect: "Deny", Principal: cloudaws.Principals{"AWS": {"*"}}, Action: []string{"*"}, Resource: []string{"*"},
				Condition: cloudaws.Conditions{"Bool": {"aws:SecureTransport": {"false"}}, "NumericLessThan": {"n": {"5"}}}}),
		Entry("everything else than", `[{"Effect":"Deny","NotPrincipal":{"AWS":"arn:a"},"NotAction":"iam:*","NotResource":"arn:b"}]`,
			cloudaws.PolicyStatement{Effect: "Deny", NotPrincipal: cloudaws.Principals{"AWS": {"arn:a"}}, NotAction: []string{"iam:*"}, NotResource: []string{"arn:b"}}),
	)

	DescribeTable("reads nothing else", func(raw string) {
		var policy cloudaws.PolicyDocument
		Expect(json.Unmarshal([]byte(`{"Statement":[`+raw+`]}`), &policy)).NotTo(Succeed())
	},
		Entry("a principal of no kind", `{"Principal":"arn:a"}`),
		Entry("an action that is an object", `{"Action":{"a":"b"}}`),
		Entry("a value that is null", `{"Action":[null]}`),
	)
})
