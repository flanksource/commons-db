package providers_test

import (
	"sync"
	"time"

	context "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/searchactivity"
	"github.com/flanksource/commons-db/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// searchSessionRecord is what a walk's diagnostics handed back through their
// callbacks. progressed is closed on the first sample that saw a page read
// (any sample, with anySample), which is what releases a held search.
type searchSessionRecord struct {
	mu         sync.Mutex
	once       sync.Once
	progressed chan struct{}
	anySample  bool
	sessions   []query.ServerSession
	samples    []searchactivity.Sample
	completed  []searchactivity.Completion
	errors     []error
}

func (r *searchSessionRecord) diagnostics(autoDiagnose time.Duration) *query.ProviderDiagnostics {
	return query.NewDiagnostics(query.DiagnosticOptions{
		Provider: "opensearch", Walk: true, Detail: query.DiagnosticFull, AutoDiagnose: autoDiagnose,
		OnSession:        func(s query.ServerSession) { r.mu.Lock(); r.sessions = append(r.sessions, s); r.mu.Unlock() },
		OnSample:         r.sample,
		OnSampleError:    func(err error) { r.mu.Lock(); r.errors = append(r.errors, err); r.mu.Unlock() },
		OnSearchComplete: func(c searchactivity.Completion) { r.completed = append(r.completed, c) },
	})
}

func (r *searchSessionRecord) sample(s query.ServerSample) {
	sample := s.(searchactivity.Sample)
	r.mu.Lock()
	r.samples = append(r.samples, sample)
	r.mu.Unlock()
	if r.anySample || sample.Pages > 0 {
		r.once.Do(func() { close(r.progressed) })
	}
}

func ptrTo[T any](value T) *T { return &value }

var _ = Describe("opensearch diagnostics", func() {
	It("records the search body it sent, the endpoint it went to and what came back", func() {
		var capture openSearchCapture
		server := stubOpenSearch(&capture)
		defer server.Close()

		profile := openSearchProfile(server.URL, map[string]any{
			"search": map[string]any{
				"timeField": "@timestamp",
				"query":     map[string]any{"op": "term", "field": "service", "value": "api"},
			},
		})
		profile.Params = []query.ParamDef{{Name: "since", Role: query.ParamRoleTimeFrom}}

		diagnostics := query.NewDiagnostics(query.DiagnosticOptions{Provider: "opensearch", Query: profile.Query, Options: profile.Provider.Options, Detail: query.DiagnosticFull})
		ctx := query.WithDiagnosticSink(context.New(), diagnostics)
		_, err := query.Execute(ctx, profile, map[string]any{"since": "now-6h"})
		Expect(err).ToNot(HaveOccurred())

		snapshot := diagnostics.Snapshot()
		// The range clause exists only at execution time — it is folded onto the
		// time field out of a param the profile declares and the URL supplies —
		// so a debug view that reports the profile's options reports a query
		// nobody ran.
		Expect(snapshot.Request.Query).To(ContainSubstring(`"gte":"now-6h"`))
		Expect(snapshot.Request.Query).To(ContainSubstring(`"service":"api"`))
		Expect(snapshot.Request.Details).To(HaveKeyWithValue("index", "logs-*"))

		Expect(snapshot.Request.Method).To(Equal("POST"))
		Expect(snapshot.Request.URL).To(HavePrefix(server.URL))
		Expect(snapshot.Request.URL).To(ContainSubstring("_search"))
		Expect(snapshot.Request.Headers).To(HaveKeyWithValue("Content-Type", "application/json"))

		Expect(snapshot.Response.Status).To(Equal(200))
		Expect(snapshot.Response.Headers).To(HaveKeyWithValue("Content-Type", "application/json"))
		Expect(snapshot.Response.Preview).To(ContainSubstring("hits"))
		Expect(snapshot.Response.Details).To(HaveKeyWithValue("index", "logs-*"))
	})

	It("tags every page of a walk with one opaque id and samples the cluster while it runs", func() {
		sampled := make(chan struct{})
		capture := &openSearchCapture{scrollPages: 2, hold: sampled, holdAt: 1}
		server := stubOpenSearch(capture)
		defer server.Close()
		record := &searchSessionRecord{progressed: sampled}

		profile := query.Profile{Name: "walk", Query: `{"query":{"match_all":{}}}`, Order: query.Order{{Column: "message", Unique: true}},
			Provider: query.ProviderConfig{Type: "opensearch", Options: map[string]any{"address": server.URL, "index": "logs-*", "pagingThreshold": 0}}}
		diagnostics := record.diagnostics(-1)
		var rows int
		for page, err := range query.ExecutePages(query.WithDiagnosticSink(context.New(), diagnostics), profile, query.PageRequest{Limit: 1, Strategy: query.PagingCursor}) {
			Expect(err).NotTo(HaveOccurred())
			rows += len(page.Rows)
		}
		Expect(rows).To(Equal(2))

		Expect(record.sessions).NotTo(BeEmpty())
		opaqueID := record.sessions[0].QueryID
		Expect(opaqueID).To(HavePrefix("commons-db-query-"))
		// The session is recorded as the walk starts, and again once the first
		// sample has named the cluster it runs on.
		Expect(record.sessions).To(Equal([]query.ServerSession{
			{Engine: "opensearch", QueryID: opaqueID, Database: "logs-*"},
			{Engine: "opensearch", QueryID: opaqueID, Database: "logs-*", Server: "logs-test"},
		}))
		Expect(capture.opaqueIDs).To(Equal([]string{opaqueID, opaqueID, opaqueID}))
		Expect(record.samples).To(ContainElement(SatisfyAll(
			HaveField("State", searchactivity.StateRunning),
			HaveField("QueryID", opaqueID),
			HaveField("Cluster", "logs-test"),
			HaveField("SearchProgress", searchactivity.SearchProgress{
				Pages: 1, RowsRead: 1, TotalHits: ptrTo(int64(2)), TotalRelation: "eq", PercentComplete: ptrTo(50.0),
			}),
		)))
		Expect(record.errors).To(BeEmpty())
		Expect(record.completed).To(Equal([]searchactivity.Completion{{QueryID: opaqueID, Progress: searchactivity.SearchProgress{
			Pages: 3, RowsRead: 2, TotalHits: ptrTo(int64(2)), TotalRelation: "eq", PercentComplete: ptrTo(100.0),
		}}}))
		// The sampler rides its own client, so the exchange recorded is still
		// the search that opened the walk, not a _tasks read.
		Expect(diagnostics.Snapshot().Request.URL).To(ContainSubstring("/logs-*/_search"))
	})

	It("samples an opentelemetry walk through the OpenSearch connection it reads", func() {
		sampled := make(chan struct{})
		capture := &openSearchCapture{hold: sampled}
		server := stubOpenSearch(capture)
		defer server.Close()
		record := &searchSessionRecord{progressed: sampled, anySample: true}

		ctx := context.New().WithConnectionResolver(func(_ context.Context, reference string) (*models.Connection, error) {
			switch reference {
			case "connection://traces":
				return &models.Connection{Name: "traces", Type: models.ConnectionTypeOpenTelemetry,
					Properties: types.JSONStringMap{"connection": "connection://spans"}}, nil
			case "connection://spans":
				return &models.Connection{Name: "spans", Type: models.ConnectionTypeOpenSearch, URL: server.URL}, nil
			}
			return nil, nil
		})
		profile := query.Profile{Name: "spans", Provider: query.ProviderConfig{
			Type: "opentelemetry", Connection: "connection://traces", Options: map[string]any{"index": "logs", "format": "flat"}}}
		_, err := query.Execute(query.WithDiagnosticSink(ctx, record.diagnostics(-1)), profile, nil)
		Expect(err).NotTo(HaveOccurred())

		Expect(record.sessions).NotTo(BeEmpty())
		Expect(record.sessions[0].Engine).To(Equal("opensearch"))
		Expect(capture.opaqueIDs).NotTo(BeEmpty())
		Expect(capture.opaqueIDs).To(HaveEach(record.sessions[0].QueryID))
		Expect(record.samples).NotTo(BeEmpty())
	})

	It("sends no opaque id and samples nothing when nobody asked for a session", func() {
		capture := &openSearchCapture{scrollPages: 2}
		server := stubOpenSearch(capture)
		defer server.Close()

		profile := query.Profile{Name: "walk", Query: `{"query":{"match_all":{}}}`, Order: query.Order{{Column: "message", Unique: true}},
			Provider: query.ProviderConfig{Type: "opensearch", Options: map[string]any{"address": server.URL, "index": "logs-*", "pagingThreshold": 0}}}
		diagnostics := query.NewDiagnostics(query.DiagnosticOptions{Provider: "opensearch", Detail: query.DiagnosticFull})
		for _, err := range query.ExecutePages(query.WithDiagnosticSink(context.New(), diagnostics), profile, query.PageRequest{Limit: 1, Strategy: query.PagingCursor}) {
			Expect(err).NotTo(HaveOccurred())
		}

		Expect(capture.opaqueIDs).To(Equal([]string{"", "", ""}))
		Expect(capture.samplerPaths).To(BeEmpty())
	})

	It("leaves an ordinary run unrecorded", func() {
		var capture openSearchCapture
		server := stubOpenSearch(&capture)
		defer server.Close()

		profile := openSearchProfile(server.URL, map[string]any{
			"search": map[string]any{"query": map[string]any{"op": "match_all"}},
		})
		_, err := query.Execute(context.New(), profile, nil)
		Expect(err).ToNot(HaveOccurred())
	})
})
