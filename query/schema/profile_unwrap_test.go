package schema_test

import (
	"github.com/flanksource/commons-db/query/schema"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("OpenTelemetry unwrap schema", func() {
	It("marks the unwrap field as a document field name and the list as previewable, so the editor needs no key-specific code", func() {
		options := schema.ProfileComponents()["opentelemetry"]["properties"].(schema.Schema)["options"].(schema.Schema)["properties"].(schema.Schema)
		unwrap := options["unwrap"].(schema.Schema)
		field := unwrap["items"].(schema.Schema)["properties"].(schema.Schema)["field"].(schema.Schema)

		Expect(field["x-clicky-field-names"]).To(BeTrue())
		Expect(unwrap["x-clicky-preview"]).To(Equal("unwrap"))
	})

	It("offers an index field picker for every OpenTelemetry option that names a document field, and only those", func() {
		options := schema.ProfileComponents()["opentelemetry"]["properties"].(schema.Schema)["options"].(schema.Schema)["properties"].(schema.Schema)
		for _, name := range []string{"dateField", "traceIdField", "spanIdField", "parentIdField", "serviceField", "operationField", "statusFields"} {
			Expect(options[name]).To(HaveKeyWithValue("x-clicky-field-names", true), name)
		}
		// A reference type and a document format are values, not field names.
		for _, name := range []string{"format", "parentRefType", "index"} {
			Expect(options[name]).NotTo(HaveKey("x-clicky-field-names"), name)
		}
	})
})
