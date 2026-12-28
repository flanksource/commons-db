package types

import (
	"encoding/json"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("a connection reference", func() {
	DescribeTable("reads back", func(raw string) {
		var scanned, decoded EnvVar
		Expect(scanned.Scan(raw)).To(Succeed())
		Expect(scanned).To(Equal(EnvVar{ValueFrom: &EnvVarSource{Connection: &raw}}))
		Expect(scanned.String()).To(Equal(raw))
		Expect(scanned.IsEmpty()).To(BeFalse())
		Expect(scanned.Value()).To(Equal(raw))
		data, err := json.Marshal(scanned)
		Expect(err).NotTo(HaveOccurred())
		Expect(data).To(MatchJSON(`{"valueFrom":{"connection":"` + raw + `"}}`))
		Expect(json.Unmarshal(data, &decoded)).To(Succeed())
		Expect(decoded).To(Equal(scanned))
		Expect(*scanned.DeepCopy()).To(Equal(scanned))
	},
		Entry("a name", "connection://orders"),
		Entry("a namespace or a plugin, and a name", "connection://telltale-vault/anthropic-key"),
		Entry("the child of a plugin's connection", "connection://acme/uat-east/db"),
	)

	DescribeTable("refuses what is none, and does not repeat it", func(raw string) {
		var scanned EnvVar
		err := scanned.Scan(raw)
		Expect(err).To(MatchError(And(ContainSubstring("want connection://<name>"), Not(ContainSubstring("hunter2")))))
		Expect(scanned).To(Equal(EnvVar{}))
	},
		Entry("no name", "connection://"),
		Entry("an empty part", "connection://hunter2//orders"),
		Entry("too many parts", "connection://a/b/c/hunter2"),
		Entry("a login", "connection://app:hunter2@orders"),
		Entry("a query", "connection://orders?password=hunter2"),
		Entry("a space", "connection://orders hunter2"),
	)

	It("never turns a wrong one into a literal value", func() {
		wrong := "telltale-vault/hunter2"
		value := EnvVar{ValueFrom: &EnvVarSource{Connection: &wrong}}
		Expect(value.IsEmpty()).To(BeFalse())
		_, err := value.Value()
		Expect(err).To(MatchError(Not(ContainSubstring("hunter2"))))
		Expect((&EnvVar{}).Scan(value.String())).NotTo(Succeed())
	})

	It("is empty without a reference", func() {
		Expect(EnvVar{ValueFrom: &EnvVarSource{Connection: new(string)}}.IsEmpty()).To(BeTrue())
	})
})
