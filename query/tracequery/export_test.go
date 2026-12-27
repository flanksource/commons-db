package tracequery

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("exporting an opened trace", func() {
	at := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	spans := []Span{
		{TraceID: "t/1", SpanID: "query", ParentID: "root", StartedAt: at.Add(20 * time.Millisecond), DurationMs: 1234.5, Service: "db", Operation: "SELECT", Status: "error",
			Attributes: map[string]any{"db.statement": "SELECT a | b\nFROM <script>alert(1)</script>", "rows": 3}, Resource: map[string]any{"host": "one"}},
		{TraceID: "t/1", SpanID: "root", StartedAt: at, DurationMs: 2000, Service: "web", Operation: "POST /orders", Status: "ok", Resource: map[string]any{"host": "one"}},
	}
	export := func(format string) *httptest.ResponseRecorder {
		service := Service{Read: func(context.Context, Request, ReadOptions) ([]Span, error) { return spans, nil }}
		response := httptest.NewRecorder()
		Handler(service, "lab").ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/t%2F1?__export="+format, nil))
		if out := os.Getenv("TRACE_EXPORT_OUT"); out != "" {
			Expect(os.WriteFile(out+"."+format, response.Body.Bytes(), 0o600)).To(Succeed())
		}
		return response
	}

	DescribeTable("is a download in each format", func(format, mime, extension string) {
		response := export(format)
		Expect(response.Code).To(Equal(http.StatusOK), response.Body.String())
		Expect(response.Header().Get("Content-Type")).To(Equal(mime))
		Expect(response.Header().Get("Content-Disposition")).To(Equal(`attachment; filename="trace-t_1.` + extension + `"`))
		Expect(response.Header().Get("Content-Security-Policy")).To(Equal("sandbox"))
		Expect(response.Body.String()).To(And(ContainSubstring("POST /orders"), ContainSubstring("db.statement")))
	},
		Entry("json", "json", "application/json", "json"),
		Entry("markdown", "markdown", "text/markdown; charset=utf-8", "md"),
		Entry("html", "html", "text/html; charset=utf-8", "html"),
	)

	It("documents a response for each media type it downloads", func() {
		content := DetailResponse("Trace result").Content
		Expect(slices.Sorted(maps.Keys(content))).To(Equal([]string{"application/json", "application/pdf", "text/html", "text/markdown"}))
		Expect(content["application/json"].Schema.Properties).To(HaveKey("spans"))
		Expect(content["application/pdf"].Schema.Format).To(Equal("binary"))
	})

	It("lists spans under their parents, with each value once and on one table row", func() {
		text := export("markdown").Body.String()
		Expect(text).To(HavePrefix("# POST /orders"))
		Expect(strings.Index(text, "### Span 1: POST /orders")).To(BeNumerically("<", strings.Index(text, "### Span 2: SELECT")))
		Expect(text).To(MatchRegexp(`› SELECT.*\+20 ms.*1\.23 s.*error`))
		Expect(text).To(MatchRegexp(`(?m)^\| *db\.statement *\| *SELECT a \\\| b.*FROM.*\|$`))
		Expect(strings.Count(text, "| host")).To(Equal(1))
	})

	It("writes span values into a page as text", func() {
		page := export("html").Body.String()
		Expect(page).To(HavePrefix("<!DOCTYPE html>"))
		Expect(page).NotTo(ContainSubstring("<script>alert(1)"))
	})

	It("stops indenting a chain of calls past the deepest level", func() {
		chain := Detail{}
		for i := range 2 * maxIndentLevels {
			chain.Spans = append(chain.Spans, Span{SpanID: fmt.Sprint(i), ParentID: fmt.Sprint(i - 1), StartedAt: at.Add(time.Duration(i) * time.Millisecond), Operation: "call"})
		}
		text, err := chain.Export("markdown")
		Expect(err).NotTo(HaveOccurred())
		Expect(text).To(ContainSubstring(strings.Repeat("› ", maxIndentLevels) + "call"))
		Expect(text).NotTo(ContainSubstring(strings.Repeat("› ", maxIndentLevels+1)))
	})

	It("refuses a format it does not have", func() {
		response := export("docx")
		Expect(response.Code).To(Equal(http.StatusBadRequest))
		Expect(response.Body.String()).To(ContainSubstring("docx"))
	})
})
