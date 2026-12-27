package curl

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("local HTTP transfers", func() {
	var c *Client
	It("reports safe transfer diagnostics without credentials", func(ctx SpecContext) {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Set-Cookie", "session=private-value")
		}))
		defer s.Close()
		res, err := c.HTTP(ctx, HTTPRequest{URL: s.URL + "?secret=private-value", Headers: map[string]string{"Authorization": "Bearer private-value"}, Diagnostics: &DiagnosticsOptions{Verbose: ptr(true)}})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Diagnostics).To(ContainSubstring("HTTP/"))
		Expect(res.Diagnostics).NotTo(ContainSubstring("private-value"))
	})
	BeforeEach(func() {
		var err error
		c, err = NewClient(Options{Timeout: "4s"})
		Expect(err).NotTo(HaveOccurred())
	})
	It("follows redirects, retries transient failures and reports final headers", func(ctx SpecContext) {
		var attempts atomic.Int32
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/" {
				http.Redirect(w, r, "/target", 302)
				return
			}
			if attempts.Add(1) == 1 {
				w.WriteHeader(503)
				return
			}
			w.Header().Set("X-Final", "true")
			fmt.Fprint(w, `{"ok":true}`)
		}))
		defer s.Close()
		res, err := c.HTTP(ctx, HTTPRequest{URL: s.URL, HTTP: &HTTPOptions{Location: ptr(true)}, Retry: &RetryOptions{Retry: ptr(1)}})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Headers.Get("X-Final")).To(Equal("true"))
		Expect(res.EffectiveURL).To(Equal(s.URL + "/target"))
		Expect(res.AsJSON()).To(Equal(map[string]any{"ok": true}))
		Expect(attempts.Load()).To(Equal(int32(2)))
	})
	It("submits credentials and a binary body with a private config", func(ctx SpecContext) {
		s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			u, p, ok := r.BasicAuth()
			if !ok || u != "test" || p != "a\"b\\c" || r.Method != "PATCH" {
				w.WriteHeader(401)
				return
			}
			_, _ = io.Copy(w, r.Body)
		}))
		defer s.Close()
		req := HTTPRequest{URL: s.URL, Username: "test", Password: "a\"b\\c", Method: PATCH, Body: "@local\r\n\x00"}
		_, err := c.HTTP(ctx, req)
		Expect(err).To(BeAssignableToTypeOf(&ExitError{}))
		req.TLS = &TLSOptions{InsecureSkipVerify: ptr(true)}
		res, err := c.HTTP(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.AsString()).To(Equal(req.Body))
	})
	It("sends multipart text literally and streams uploads and downloads", func(ctx SpecContext) {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == POST {
				fmt.Fprint(w, r.FormValue("title"))
				return
			}
			_, _ = io.Copy(w, r.Body)
		}))
		defer s.Close()
		res, err := c.HTTP(ctx, HTTPRequest{URL: s.URL, Transfer: &TransferOptions{FormString: []string{"title=@literal"}}})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.AsString()).To(Equal("@literal"))
		var out bytes.Buffer
		_, err = c.HTTP(ctx, HTTPRequest{URL: s.URL + "/file", Upload: strings.NewReader("streamed"), Output: &out})
		Expect(err).NotTo(HaveOccurred())
		Expect(out.String()).To(Equal("streamed"))
	})
	It("cancels in flight and bounds buffers", func(ctx SpecContext) {
		started := make(chan struct{})
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/slow" {
				close(started)
				<-r.Context().Done()
				return
			}
			fmt.Fprint(w, "too long")
		}))
		defer s.Close()
		child, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		go func() {
			select {
			case <-started:
				cancel()
			case <-child.Done():
			}
		}()
		_, err := c.Do(child, Request{URL: s.URL + "/slow"})
		Expect(err).To(MatchError(context.Canceled))
		c.options.MaxBodyBytes = 2
		_, err = c.Do(ctx, Request{URL: s.URL})
		Expect(err).To(MatchError(ContainSubstring("exceeds")))
	})
})
