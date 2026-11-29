package schema_test

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/schema"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Profile output schema", func() {
	output := func(document schema.Schema) map[string]any {
		return document["properties"].(map[string]any)["output"].(map[string]any)
	}

	It("offers the supported output formats as a closed, described choice list", func() {
		field := schema.Profile()["properties"].(schema.Schema)["output"].(schema.Schema)
		items := field["items"].(schema.Schema)

		var names []string
		descriptions := map[string]string{}
		for _, format := range query.OutputFormats {
			names = append(names, format.Name)
			descriptions[format.Name] = format.Description
		}

		Expect(field["type"]).To(Equal("array"))
		Expect(field["uniqueItems"]).To(BeTrue())
		Expect(field["description"]).NotTo(BeEmpty())
		Expect(items["enum"]).To(Equal(names))
		Expect(items["x-enum-descriptions"]).To(Equal(descriptions))
		for name, description := range descriptions {
			Expect(description).NotTo(BeEmpty(), name)
		}
	})

	It("keeps the checked-in output schemas aligned with the generator", func() {
		for _, file := range []string{"profile.json", "src/profile.json"} {
			body, err := os.ReadFile(filepath.Join("..", "..", "schemas", file))
			Expect(err).NotTo(HaveOccurred())
			var document schema.Schema
			Expect(json.Unmarshal(body, &document)).To(Succeed())
			expected, err := schema.JSON(schema.ProfileSource()["properties"].(schema.Schema)["output"].(schema.Schema))
			Expect(err).NotTo(HaveOccurred())
			actual, err := schema.JSON(output(document))
			Expect(err).NotTo(HaveOccurred())
			Expect(actual).To(MatchJSON(expected), file)
		}
	})
})
