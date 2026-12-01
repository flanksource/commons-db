package schemas_test

import (
	"encoding/json"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/schemas"
)

func TestSchemas(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "schemas")
}

var _ = Describe("Profile", func() {
	It("declares a profile column's filter, with its control kinds", func() {
		var document struct {
			Properties struct {
				Columns struct {
					Items struct {
						Properties struct {
							Filter struct {
								Properties struct {
									Kind struct {
										Enum []string `json:"enum"`
									} `json:"kind"`
								} `json:"properties"`
							} `json:"filter"`
						} `json:"properties"`
					} `json:"items"`
				} `json:"columns"`
			} `json:"properties"`
		}
		Expect(json.Unmarshal(schemas.Profile(), &document)).To(Succeed())
		Expect(document.Properties.Columns.Items.Properties.Filter.Properties.Kind.Enum).To(ContainElements("terms", "range", "none"))
	})
})
