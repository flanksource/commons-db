package schema_test

import (
	"github.com/flanksource/commons-db/query/schema"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Profile form order", func() {
	It("places every field, from what the profile reads to its icon", func() {
		order := map[string]any{}
		for name, property := range schema.ProfileSource()["properties"].(schema.Schema) {
			order[name] = property.(schema.Schema)["x-clicky-order"]
			Expect(order[name]).ToNot(BeNil(), "field %q has no place in the form", name)
		}
		Expect(order).To(HaveKeyWithValue("profile", 0))
		Expect(order["provider"]).To(BeNumerically("<", order["query"].(int)))
		Expect(order["query"]).To(BeNumerically("<", order["render"].(int)))
		Expect(order["icon"]).To(Equal(len(order) - 1))
	})
})
