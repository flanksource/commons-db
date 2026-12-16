package connections

import (
	"net/http/httptest"
	"strings"

	"github.com/flanksource/commons-db/models"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("SQL Server estimated plan", func() {
	DescribeTable("rejects an invalid request before opening the database", func(kind, body, message string) {
		w := httptest.NewRecorder()
		h := &connectionBrowserHandler{}
		h.serveExplain(w, httptest.NewRequest("POST", "/browser/explain", strings.NewReader(body)), &models.Connection{Type: kind})
		Expect(w.Code).To(Equal(400))
		Expect(w.Body.String()).To(ContainSubstring(message))
	}, Entry("non SQL Server", "postgres", `{"sql":"select 1"}`, "SQL Server"),
		Entry("empty SQL", models.ConnectionTypeSQLServer, `{"sql":" "}`, "sql is required"),
		Entry("actual execution", models.ConnectionTypeSQLServer, `{"sql":"select 1","actual":true}`, "unknown field"))
})
