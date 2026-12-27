package curl

import (
	"context"
	"encoding/json"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCurl(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Portable curl")
}

var _ = Describe("generated options", func() {
	It("stacks request fields and nested options in one column for every protocol", func() {
		for _, protocol := range Protocols() {
			form, err := Schema(protocol)
			Expect(err).NotTo(HaveOccurred())
			Expect(form["x-columns"]).To(Equal(1), string(protocol))
			for name, field := range form["properties"].(JSONSchema) {
				group := field.(JSONSchema)
				if group["properties"] != nil {
					Expect(group["x-columns"]).To(Equal(1), "%s.%s", protocol, name)
				}
			}
		}
	})

	It("accounts for every upstream option and scopes FTP enums", func() {
		Expect(Catalog()).To(HaveLen(278))
		schema, err := Schema(ProtocolFTP)
		Expect(err).NotTo(HaveOccurred())
		data, err := json.Marshal(schema)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(ContainSubstring(`"enum":["multicwd","nocwd","singlecwd"]`))
		Expect(string(data)).NotTo(ContainSubstring(`"http2"`))
	})
})

var _ = Describe("curl transfers", func() {
	It("sends headers and preserves binary data separately from metadata", func() {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Test", r.Header.Get("X-Test"))
			w.WriteHeader(201)
			_, _ = w.Write([]byte("binary\x00data"))
		}))
		defer srv.Close()
		c, err := NewClient(Options{Timeout: "5s"})
		Expect(err).NotTo(HaveOccurred())
		resp, err := c.HTTP(context.Background(), HTTPRequest{URL: srv.URL, Headers: map[string]string{"X-Test": "abc"}})
		Expect(err).NotTo(HaveOccurred())
		defer resp.Body.Close()
		Expect(resp.StatusCode).To(Equal(201))
		Expect(resp.Headers.Get("X-Test")).To(Equal("abc"))
		Expect(resp.AsString()).To(Equal("binary\x00data"))
	})
})
