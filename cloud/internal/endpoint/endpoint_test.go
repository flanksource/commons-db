package endpoint_test

import (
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
