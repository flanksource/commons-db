package sessions

import (
	"github.com/google/uuid"
	"github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"time"
)

var _ = ginkgo.Describe("connection trace provider options", func() {
	ginkgo.It("binds a recorded capture to the authorized connection", func() {
		id := uuid.New()
		req, err := connectionTraceInput{Database: "warehouse"}.startRequest(id, "connection://example", time.Minute)
		Expect(err).NotTo(HaveOccurred())
		Expect(req.SessionProfile).To(Equal(connectionTraceProfile(id)))
		Expect(req.Kind).To(Equal("sql_xevent"))
		Expect(req.Params).To(ContainSubstring(`"connection":"connection://example"`))
		Expect(req.StopAt).NotTo(BeNil())
	})
	ginkgo.It("scopes to the database the form named, as a database pattern", func() {
		options := connectionTraceInput{Database: " warehouse ", Users: []string{"svc"}}.providerOptions("trace")

		Expect(options).To(HaveKeyWithValue("databases", []string{"warehouse"}))
		Expect(options).To(HaveKeyWithValue("sessionName", "trace"))
		Expect(options).To(HaveKeyWithValue("users", []string{"svc"}))
		Expect(options).NotTo(HaveKey("database"))
	})

	ginkgo.It("leaves the scope to the connection's own database when the form names none", func() {
		options := connectionTraceInput{Database: "  "}.providerOptions("trace")

		Expect(options).NotTo(HaveKey("databases"))
	})
})
