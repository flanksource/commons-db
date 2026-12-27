package endpoint_test

import (
	"errors"
	"fmt"
	"net/url"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/cloud/internal/endpoint"
)

func TestEndpoint(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "cloud/internal/endpoint")
}

var _ = DescribeTable("Redact", func(address, want string) {
	Expect(endpoint.Redact(address)).To(Equal(want))
},
	Entry("userinfo, path and query", "http://user:secret@example.com:8080/path?key=secret#secret", "http://(hidden)@example.com:8080/path?(hidden)"),
	Entry("unreadable", "http://user:secret@exa mple.com:x", "(hidden)"),
	Entry("userinfo without a scheme", "user:secret@example.com", "(hidden)"),
	Entry("no scheme", "localhost:9000", "localhost:9000"),
)

var _ = DescribeTable("Secure", func(address string, want bool) {
	Expect(endpoint.Secure(address)).To(Equal(want))
},
	Entry("https", "https://sts.example.com/token", true),
	Entry("this machine", "http://127.0.0.1:4566", true),
	Entry("this machine, IPv6", "http://[::1]:4566", true),
	Entry("this machine by name", "http://localhost", true),
	Entry("another machine", "http://sts.example.com", false),
	Entry("a name that only looks local", "http://localhost.example.com", false),
	Entry("userinfo that only looks local", "http://127.0.0.1@example.com", false),
	Entry("no scheme", "sts.example.com", false),
	Entry("another scheme", "ftp://127.0.0.1", false),
	Entry("nothing", "", false),
)

var _ = DescribeTable("SecureRoot", func(address string, want bool) {
	Expect(endpoint.SecureRoot(address)).To(Equal(want))
},
	Entry("https", "https://api.example.com/v1", true),
	Entry("another machine", "http://api.example.com", false),
	Entry("a query, which paths cannot follow", "https://api.example.com?key=secret", false),
	Entry("a fragment", "https://api.example.com#secret", false),
)

var _ = Describe("CleanError", func() {
	It("hides what an address has in it, and keeps the cause", func() {
		cause := errors.New("connection refused")
		err := endpoint.CleanError(fmt.Errorf("sending: %w", &url.Error{Op: "Put", URL: "https://api.example.com/upload?upload_id=secret", Err: cause}))
		Expect(err).To(MatchError(cause))
		Expect(err.Error()).To(Equal(`Put "https://api.example.com/upload?(hidden)": connection refused`))
	})

	It("leaves any other error alone", func() {
		err := errors.New("other")
		Expect(endpoint.CleanError(err)).To(BeIdenticalTo(err))
	})
})
