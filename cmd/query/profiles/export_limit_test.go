package profiles

import (
	"net/http/httptest"

	"github.com/flanksource/commons-db/query"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("loaded rows export", func() {
	It("caps a multi-page download independently of page size", func() {
		req, err := parseExportRequest(httptest.NewRequest("GET", "/?format=csv&scope=all&exportLimit=720", nil), query.Profile{})
		Expect(err).NotTo(HaveOccurred())
		Expect(req.maxRows).To(Equal(720))
		Expect(IsReservedParam("exportLimit")).To(BeTrue())
	})
	DescribeTable("refuses invalid bounds", func(params string) {
		_, err := parseExportRequest(httptest.NewRequest("GET", "/?format=csv&"+params, nil), query.Profile{})
		Expect(err).To(MatchError(ContainSubstring("exportLimit")))
	}, Entry("negative", "scope=all&exportLimit=-1"), Entry("over ceiling", "scope=all&exportLimit=99999999"), Entry("page", "scope=page&exportLimit=5"))
})
