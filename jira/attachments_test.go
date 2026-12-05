package jira_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"time"

	httpclient "github.com/flanksource/commons/http"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/jira"
)

var _ = Describe("Attachment upload", func() {
	var files []string
	BeforeEach(func() {
		dir := GinkgoT().TempDir()
		files = []string{filepath.Join(dir, "first.txt"), filepath.Join(dir, "second.txt")}
		for _, path := range files {
			Expect(os.WriteFile(path, []byte(filepath.Base(path)), 0600)).To(Succeed())
		}
	})

	It("streams both files in one multipart request", func() {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer GinkgoRecover()
			Expect(r.ContentLength).To(Equal(int64(-1)), "the request body should be streamed")
			Expect(r.Method).To(Equal(http.MethodPost))
			Expect(r.URL.Path).To(Equal("/rest/api/3/issue/ABC-1/attachments"))
			Expect(r.Header.Get("X-Atlassian-Token")).To(Equal("no-check"))
			reader, err := r.MultipartReader()
			Expect(err).ToNot(HaveOccurred())
			for _, path := range files {
				part, err := reader.NextPart()
				Expect(err).ToNot(HaveOccurred())
				Expect(part.FormName()).To(Equal("file"))
				Expect(part.FileName()).To(Equal(filepath.Base(path)))
				data, err := io.ReadAll(part)
				Expect(err).ToNot(HaveOccurred())
				Expect(string(data)).To(Equal(filepath.Base(path)))
			}
			_, err = reader.NextPart()
			Expect(err).To(MatchError(io.EOF))
			_, _ = io.WriteString(w, `[{"id":"10001"},{"id":"10002"}]`)
		}))
		DeferCleanup(server.Close)
		client, err := jira.NewClient(context.Background(), basic(server.URL))
		Expect(err).ToNot(HaveOccurred())

		got, err := client.UploadAttachments(context.Background(), "ABC-1", files)
		Expect(err).ToNot(HaveOccurred())
		Expect(got).To(MatchJSON(json.RawMessage(`[{"id":"10001"},{"id":"10002"}]`)))
	})

	It("returns the server error when the transport stops consuming the body", func(ctx SpecContext) {
		transport := httpclient.NewClient().Use(func(http.RoundTripper) http.RoundTripper {
			return roundTripFunc(func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				_, err := io.ReadFull(r.Body, make([]byte, 1))
				Expect(err).ToNot(HaveOccurred())
				return &http.Response{StatusCode: http.StatusForbidden, Body: io.NopCloser(strings.NewReader("upload rejected"))}, nil
			})
		})
		client, err := jira.NewClient(ctx, basic("acme"), jira.WithHTTPClient(transport))
		Expect(err).ToNot(HaveOccurred())
		_, err = client.UploadAttachments(ctx, "ABC-1", files)
		Expect(err).To(MatchError(ContainSubstring("HTTP 403: upload rejected")))
	}, SpecTimeout(5*time.Second))

	It("returns a file error for a missing attachment", func(ctx SpecContext) {
		client, err := jira.NewClient(ctx, basic("acme"))
		Expect(err).ToNot(HaveOccurred())
		_, err = client.UploadAttachments(ctx, "ABC-1", append(files, filepath.Join(GinkgoT().TempDir(), "missing")))
		Expect(err).To(MatchError(os.ErrNotExist))
	}, SpecTimeout(5*time.Second))

	It("stops the upload when the request context is canceled", func(ctx SpecContext) {
		uploadCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		transport := httpclient.NewClient().Use(func(http.RoundTripper) http.RoundTripper {
			return roundTripFunc(func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				_, err := io.ReadFull(r.Body, make([]byte, 1))
				Expect(err).ToNot(HaveOccurred())
				cancel()
				return nil, r.Context().Err()
			})
		})
		client, err := jira.NewClient(ctx, basic("acme"), jira.WithHTTPClient(transport))
		Expect(err).ToNot(HaveOccurred())
		_, err = client.UploadAttachments(uploadCtx, "ABC-1", files)
		Expect(err).To(MatchError(context.Canceled))
	}, SpecTimeout(5*time.Second))
})
