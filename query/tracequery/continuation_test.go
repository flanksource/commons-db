package tracequery

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("trace continuations", func() {
	at := time.Now().UTC().Add(-time.Minute)
	service := Service{Read: func(context.Context, Request, ReadOptions) ([]Span, error) {
		return []Span{{TraceID: "a", SpanID: "1", StartedAt: at}, {TraceID: "b", SpanID: "2", StartedAt: at}}, nil
	}}
	get := func(path string) string {
		w := httptest.NewRecorder()
		Handler(service, "records").ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		Expect(w.Code).To(Equal(200), w.Body.String())
		return w.Body.String()
	}
	It("resumes tied traces exactly once and replays retries", func() {
		var result struct {
			Next   string `json:"nextToken"`
			Traces []Summary
		}
		Expect(json.Unmarshal([]byte(get("/?limit=1")), &result)).To(Succeed())
		Expect(result.Next).NotTo(BeEmpty())
		Expect(result.Traces[0].TraceID).To(Equal("a"))
		path := "/?continuationToken=" + url.QueryEscape(result.Next)
		next := get(path)
		Expect(get(path)).To(MatchJSON(next))
		var last SearchResult
		Expect(json.Unmarshal([]byte(next), &last)).To(Succeed())
		Expect(listedIDs(last.Traces)).To(Equal([]string{"b"}))
		Expect(next).NotTo(ContainSubstring("nextToken"))
	})
	It("rejects expired tokens and attempts to change filters", func() {
		var result SearchResult
		Expect(json.Unmarshal([]byte(get("/?limit=1")), &result)).To(Succeed())
		for path, status := range map[string]int{
			"/?continuationToken=missing":                             410,
			"/?continuationToken=" + result.NextToken + "&minSpans=2": 400,
		} {
			w := httptest.NewRecorder()
			Handler(service, "records").ServeHTTP(w, httptest.NewRequest("GET", path, nil))
			Expect(w.Code).To(Equal(status))
		}
	})
	It("downloads only the loaded rows without repeating the search", func() {
		w := httptest.NewRecorder()
		body := strings.NewReader(`[{"traceId":"loaded"}]`)
		Handler(Service{}, "records").ServeHTTP(w, httptest.NewRequest("POST", "/?scope=loaded&__export=json", body))
		Expect(w.Code).To(Equal(200))
		var rows []Summary
		Expect(json.Unmarshal(w.Body.Bytes(), &rows)).To(Succeed())
		Expect(listedIDs(rows)).To(Equal([]string{"loaded"}))
	})
	It("exports the whole search independently of batch size", func() {
		var rows []Summary
		Expect(json.Unmarshal([]byte(get("/?limit=1&scope=all&__export=json")), &rows)).To(Succeed())
		Expect(listedIDs(rows)).To(Equal([]string{"a", "b"}))
	})
})
