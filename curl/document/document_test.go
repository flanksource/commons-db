package document

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/flanksource/commons-db/curl"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestDocuments(t *testing.T) { RegisterFailHandler(Fail); RunSpecs(t, "Documents") }

var _ = Describe("prepare", func() {
	It("selects by name before expanding and preserves scalar boundaries", func(ctx SpecContext) {
		client, err := curl.NewClient(curl.Options{})
		Expect(err).NotTo(HaveOccurred())
		batch, err := Prepare(ctx, client, Input{Sources: []Source{{"a.yaml", "name: first\nurl: '{{missing}}'\n---\nname: second\nurl: https://example.test\nbody: '{{value}}'\n"}}, Name: "second", Variables: map[string]string{"value": "text\nurl: file:///other"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(batch).To(HaveLen(1))
		Expect(batch[0].Index).To(Equal(2))
		Expect(batch[0].Request.Body).To(Equal("text\nurl: file:///other"))
	})
	It("reports the document, line and variable without exposing supplied secrets", func(ctx SpecContext) {
		c, err := curl.NewClient(curl.Options{})
		Expect(err).NotTo(HaveOccurred())
		_, err = Prepare(ctx, c, Input{Sources: []Source{{"bad.yaml", "disabled: true\n---\nname: Broken\nurl: '{{missing}}'"}}})
		Expect(err).To(MatchError(And(ContainSubstring("bad.yaml:4"), ContainSubstring("Broken"), ContainSubstring("missing"))))
	})
})
var _ = Describe("sequential execution", func() {
	It("continues after a failed transfer only when requested and still returns an error", func(ctx SpecContext) {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/fail" {
				w.WriteHeader(500)
				return
			}
			fmt.Fprint(w, "second")
		}))
		defer s.Close()
		c, err := curl.NewClient(curl.Options{})
		Expect(err).NotTo(HaveOccurred())
		entries, err := Prepare(ctx, c, Input{Sources: []Source{{"batch", "url: " + s.URL + "/fail\nhttp:\n  fail: true\n---\nurl: " + s.URL}}})
		Expect(err).NotTo(HaveOccurred())
		for _, keep := range []bool{false, true} {
			var results []Result
			err := Run(ctx, c, Batch{Entries: entries, ContinueOnError: keep, Emit: func(r Result) error { results = append(results, r); return nil }})
			Expect(err).To(HaveOccurred())
			Expect(results[0].Error).NotTo(BeEmpty())
			if keep {
				Expect(results).To(HaveLen(2))
				Expect(string(results[1].Body)).To(Equal("second"))
			} else {
				Expect(results).To(HaveLen(1))
			}
		}
	})
	It("validates before sending and preserves HTTP errors", func(ctx SpecContext) {
		var hits atomic.Int32
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(404)
			fmt.Fprint(w, "inspect")
		}))
		defer s.Close()
		c, err := curl.NewClient(curl.Options{})
		Expect(err).NotTo(HaveOccurred())
		source := "url: " + s.URL + "\n---\ndisabled: true\n---\nurl: " + s.URL
		input := Input{Sources: []Source{{"run.yaml", source + "\nunknown: true"}}}
		_, err = Prepare(ctx, c, input)
		Expect(err).To(HaveOccurred())
		Expect(hits.Load()).To(BeZero())
		input.Sources[0].Text = source
		docs, err := Prepare(ctx, c, input)
		Expect(err).NotTo(HaveOccurred())
		var results []Result
		err = Run(ctx, c, Batch{Entries: docs, Emit: func(r Result) error { results = append(results, r); return nil }})
		Expect(err).NotTo(HaveOccurred())
		Expect(hits.Load()).To(Equal(int32(2)))
		Expect(results).To(HaveLen(2))
		Expect(results[1].StatusCode).To(Equal(404))
		Expect(string(results[1].Body)).To(Equal("inspect"))
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		Expect(Run(cancelled, c, Batch{Entries: docs})).To(MatchError(context.Canceled))
	})
})
