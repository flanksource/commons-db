package kubernetes

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"

	"github.com/flanksource/commons/logger"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/client-go/rest"
)

var _ = Describe("Kubernetes API tracing", func() {
	const fakeSecret = "FAKE-SECRET-0123456789-NOT-A-REAL-CREDENTIAL"

	// traced returns what a request to path prints with every trace level on.
	traced := func(path string) string {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"items":[{"data":{"tls.crt":"`+fakeSecret+`"}}]}`)
		}))
		defer server.Close()
		log := logger.GetLogger("k8s-trace-redaction")
		log.SetLogLevel(logger.LogLevel(9))

		reader, writer, err := os.Pipe()
		Expect(err).ToNot(HaveOccurred())
		output := make(chan string)
		go func() {
			data, _ := io.ReadAll(reader)
			output <- string(data)
		}()
		stdout, stderr := os.Stdout, os.Stderr
		os.Stdout, os.Stderr = writer, writer
		func() {
			defer func() {
				os.Stdout, os.Stderr = stdout, stderr
				_ = writer.Close()
			}()
			transport := trace(log, &rest.Config{Host: server.URL}).WrapTransport(http.DefaultTransport)
			req, err := http.NewRequest(http.MethodGet, server.URL+path, nil)
			Expect(err).ToNot(HaveOccurred())
			req.Header.Set("Authorization", "Bearer "+fakeSecret)
			req.Header.Set("X-Amz-Security-Token", fakeSecret)
			resp, err := transport.RoundTrip(req)
			Expect(err).ToNot(HaveOccurred())
			Expect(resp.Body.Close()).To(Succeed())
		}()
		return <-output
	}

	DescribeTable("never prints the bodies of paths that serve credentials", func(path string) {
		Expect(traced(path)).ToNot(ContainSubstring(fakeSecret))
	},
		Entry("secrets in every namespace", "/api/v1/secrets"),
		Entry("secrets in a namespace", "/api/v1/namespaces/default/secrets/example"),
		Entry("watched secrets", "/api/v1/watch/secrets"),
		Entry("secrets behind a proxy prefix", "/k8s/clusters/example/api/v1/secrets"),
		Entry("any service account's token", "/api/v1/namespaces/default/serviceaccounts/app/token"),
		Entry("connections", "/apis/mission-control.flanksource.com/v1/namespaces/default/connections/one"),
	)

	It("still prints other requests, with their credentials masked", func() {
		output := traced("/api/v1/namespaces/default/pods?token=" + fakeSecret)
		Expect(output).To(And(ContainSubstring("/api/v1/namespaces/default/pods"), ContainSubstring("200 OK"), ContainSubstring("tls.crt")))
		Expect(output).ToNot(ContainSubstring("Bearer " + fakeSecret))
		Expect(output).ToNot(ContainSubstring("token=" + fakeSecret))
		Expect(output).ToNot(MatchRegexp(`(?i)X-Amz-Security-Token[^\n]*` + fakeSecret))
	})
})
