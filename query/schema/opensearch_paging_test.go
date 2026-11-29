package schema_test

import (
	"encoding/json"
	"github.com/flanksource/commons-db/query/schema"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("OpenSearch paging schemas", func() {
	It("publishes the connection threshold and inheritable profile overrides", func() {
		connection, err := json.Marshal(schema.Connection(schema.ConnectionOptions{}))
		Expect(err).NotTo(HaveOccurred())
		Expect(string(connection)).To(ContainSubstring(`"paging_threshold"`))
		Expect(string(connection)).To(ContainSubstring(`"default":"10000"`))
		profile, err := json.Marshal(schema.Profile())
		Expect(err).NotTo(HaveOccurred())
		Expect(string(profile)).To(ContainSubstring(`"pagingThreshold"`))
		Expect(string(profile)).To(ContainSubstring(`"pagingMode"`))
	})
})

var _ = Describe("OpenSearch default index field", func() {
	It("looks the index up from the saved connection's inspected targets", func() {
		for _, typ := range []string{"opensearch", "elasticsearch"} {
			component := schema.ConnectionComponents()[typ]["properties"].(schema.Schema)
			index := component["properties"].(schema.Schema)["properties"].(schema.Schema)["index"].(schema.Schema)
			Expect(index["x-clicky-lookup"]).To(Equal(schema.Schema{
				"url": "/api/v1/connection", "filter": "index", "searchParam": "__lookup_q", "multi": false,
				"scope": schema.Schema{"param": "id", "from": "id"},
			}), typ)
		}
	})

	It("publishes the OpenTelemetry span field options next to the canonical spans helper", func() {
		props := schema.BrowserOptions("opentelemetry")["properties"].(schema.Schema)
		for name, title := range map[string]string{
			"traceIdField": "Trace ID field", "spanIdField": "Span ID field", "parentIdField": "Parent ID field",
			"parentRefType": "Parent reference type", "serviceField": "Service field", "operationField": "Operation field",
		} {
			Expect(props[name]).To(HaveKeyWithValue("type", "string"), name)
			Expect(props[name]).To(HaveKeyWithValue("title", title), name)
		}
		Expect(props["statusFields"]).To(HaveKeyWithValue("x-clicky-field-names", true))
	})

	It("places the OpenTelemetry document-shape options in the Source panel, format as a described segmented choice", func() {
		props := schema.ProfileComponents()["opentelemetry"]["properties"].(schema.Schema)["options"].(schema.Schema)["properties"].(schema.Schema)
		format := props["format"].(schema.Schema)
		Expect(format["enum"]).To(Equal([]string{"flat", "jaeger"}))
		Expect(format["x-enum-display"]).To(Equal("segmented"))
		Expect(format["description"]).To(ContainSubstring("How span documents are shaped"))
		unwrapAs := props["unwrap"].(schema.Schema)["items"].(schema.Schema)["properties"].(schema.Schema)["as"].(schema.Schema)
		Expect(unwrapAs["enum"]).To(Equal([]string{"key_values", "json"}))
		var inSource []string
		for name, raw := range props {
			if raw.(schema.Schema)["x-clicky-section"] == "source" {
				inSource = append(inSource, name)
			}
		}
		Expect(inSource).To(ConsistOf("format", "dateField", "traceIdField", "spanIdField", "parentIdField",
			"parentRefType", "serviceField", "operationField", "statusFields", "unwrap"))
	})

	It("offers the inspected index's fields for the OpenTelemetry source field lists", func() {
		props := schema.BrowserOptions("opentelemetry")["properties"].(schema.Schema)
		for name, title := range map[string]string{"selectFields": "Select fields", "sourceExcludes": "Source excludes"} {
			field := props[name].(schema.Schema)
			Expect(field["type"]).To(Equal("array"), name)
			Expect(field["title"]).To(Equal(title), name)
			Expect(field["x-clicky-field-names"]).To(BeTrue(), name)
			Expect(field["description"]).NotTo(BeEmpty(), name)
		}
	})

	It("looks an OpenTelemetry index up in the OpenSearch connection its spans live in", func() {
		component := schema.ConnectionComponents()["opentelemetry"]["properties"].(schema.Schema)
		index := component["properties"].(schema.Schema)["properties"].(schema.Schema)["index"].(schema.Schema)
		Expect(index["x-clicky-lookup"]).To(Equal(schema.Schema{
			"url": "/api/v1/connection", "filter": "index", "searchParam": "__lookup_q", "multi": false,
			"scope": schema.Schema{"param": "connection", "from": "properties.connection"},
		}))
	})
})
