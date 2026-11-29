package profiles

import (
	"github.com/flanksource/commons-db/query"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Profile output formats", func() {
	It("lists only formats the export endpoint serves, apart from the terminal table", func() {
		for _, format := range query.OutputFormats {
			if format.Name == "table" {
				continue
			}
			Expect(supportedExportFormat(format.Name)).To(BeTrue(), format.Name)
		}
	})
})
