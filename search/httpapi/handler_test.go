package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/flanksource/commons-db/search"
	"github.com/flanksource/commons-db/search/httpapi"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestHTTPAPI(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Search HTTP API Suite")
}

var _ = DescribeTable("ParseKinds",
	func(values []string, want []search.Kind, wantErr bool) {
		kinds, err := httpapi.ParseKinds(values)
		if wantErr {
			Expect(err).To(MatchError(httpapi.ErrInvalidKind))
			return
		}
		Expect(err).NotTo(HaveOccurred())
		Expect(kinds).To(Equal(want))
	},
	Entry("none is every kind", nil, []search.Kind(nil), false),
	Entry("inclusions, repeated or comma-separated", []string{"commit,issue"}, []search.Kind{search.KindIssue, search.KindCommit}, false),
	Entry("an exclusion keeps the others", []string{"!issue"}, []search.Kind{search.KindPullRequest, search.KindCommit, search.KindRequirement, search.KindTest}, false),
	Entry("an unknown kind", []string{"policy"}, nil, true),
	Entry("a kind included and excluded", []string{"issue", "!issue"}, nil, true),
)

var _ = Describe("Handler", func() {
	known := search.IssueSource{Known: func(context.Context) ([]search.Hit, error) {
		return []search.Hit{{ID: "ACME-1", Title: "Rounding"}}, nil
	}}

	serve := func(options httpapi.Options, target string) (*httptest.ResponseRecorder, search.Result) {
		GinkgoHelper()
		api, err := httpapi.New(options)
		Expect(err).NotTo(HaveOccurred())
		recorder := httptest.NewRecorder()
		api.Handler()(recorder, httptest.NewRequest(http.MethodGet, target, nil))
		var result search.Result
		if recorder.Code == http.StatusOK {
			Expect(json.Unmarshal(recorder.Body.Bytes(), &result)).To(Succeed())
		}
		return recorder, result
	}
	allow := func(context.Context, search.Kind) error { return nil }
	sources := func(context.Context) ([]search.Source, error) { return []search.Source{known}, nil }

	It("answers the hits for q", func() {
		recorder, result := serve(httpapi.Options{Sources: sources, Authorize: allow}, "/search?q=round")
		Expect([]any{recorder.Code, result.Hits}).To(Equal([]any{http.StatusOK, []search.Hit{{Kind: search.KindIssue, Source: "jira", ID: "ACME-1", Title: "Rounding", Known: true}}}))
	})

	It("skips a refused kind instead of failing the request", func() {
		refuse := func(context.Context, search.Kind) error { return errors.New("needs spec:read") }
		recorder, result := serve(httpapi.Options{Sources: sources, Authorize: refuse}, "/search?q=round")
		Expect([]any{recorder.Code, result.Hits, result.Sources[0].Skipped}).To(Equal([]any{http.StatusOK, []search.Hit{}, "not authorized: needs spec:read"}))
	})

	DescribeTable("refuses a bad request",
		func(target string, status int) {
			recorder, _ := serve(httpapi.Options{Sources: sources, Authorize: allow}, target)
			Expect(recorder.Code).To(Equal(status))
		},
		Entry("an unknown kind", "/search?q=x&kind=policy", http.StatusBadRequest),
		Entry("a limit over the cap", "/search?q=x&limit=1000", http.StatusBadRequest),
	)

	It("fails when the host cannot build its sources", func() {
		broken := func(context.Context) ([]search.Source, error) { return nil, errors.New("no environment") }
		recorder, _ := serve(httpapi.Options{Sources: broken, Authorize: allow}, "/search?q=round")
		Expect(recorder.Code).To(Equal(http.StatusInternalServerError))
	})
})
