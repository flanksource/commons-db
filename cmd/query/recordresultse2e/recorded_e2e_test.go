package recordresultse2e

import (
	"encoding/json"
	"iter"
	"net/http"
	"net/url"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/recordresults"
	"github.com/flanksource/commons-db/recordstore/recordresults/recordresultstest"
)

// pagedRows is a provider handing its rows out a page at a time, as a span
// store does.
type pagedRows struct {
	typ  string
	rows []query.Row
}

func (p *pagedRows) Type() string                  { return p.typ }
func (p *pagedRows) PagingModes() query.PagingMode { return query.PagingOffset }
func (p *pagedRows) Execute(dbcontext.Context, query.ProviderRequest) ([]query.Row, error) {
	return p.rows, nil
}

func (p *pagedRows) Pages(_ dbcontext.Context, _ query.ProviderRequest, page query.PageRequest) iter.Seq2[query.Page, error] {
	return func(yield func(query.Page, error) bool) {
		for start := page.Offset; ; start += page.Limit {
			end := min(start+page.Limit, len(p.rows))
			more := end < len(p.rows)
			if !yield(query.Page{Rows: p.rows[start:end], HasMore: more}, nil) || !more {
				return
			}
		}
	}
}

// recordedRows records n rows of providerType into stream, as kind sent, the
// sink taking all of them past the read's own 5-row export ceiling.
func recordedRows(results *recordresults.Results, providerType, stream string, n int) {
	GinkgoHelper()
	rows := make([]query.Row, n)
	for i := range rows {
		rows[i] = query.Row{"id": i + 1, "system.unique.id": "suid", "status": 202}
	}
	query.RegisterProvider(&pagedRows{typ: providerType, rows: rows})
	sink, err := results.RecordSink("sent", stream)
	Expect(err).ToNot(HaveOccurred())
	profile := query.Profile{
		Name: "spans", Provider: query.ProviderConfig{Type: providerType}, Order: query.Order{{Column: "id", Unique: true}},
		Limits: &query.RowLimits{MaxExportRows: 5}, Columns: []query.ColumnDef{{Name: "id", Type: query.ColumnTypeNumber}},
	}
	_, err = query.Execute(query.WithRowSink(dbcontext.New(), sink, query.RowSinkOptions{}), profile)
	Expect(err).ToNot(HaveOccurred())
}

var recordedPath = "/api/v1/profile/" + url.PathEscape("records/sent")

// recordedPage reads one page of the sent kind through handler.
func recordedPage(handler http.Handler, params string) ([]map[string]any, http.Header) {
	GinkgoHelper()
	response := resultServer{handler: handler}.get(recordedPath+"?"+params, "application/json")
	Expect(response.Code).To(Equal(http.StatusOK), response.Body.String())
	var rows []map[string]any
	Expect(json.Unmarshal(response.Body.Bytes(), &rows)).To(Succeed(), response.Body.String())
	return rows, response.Header()
}

func recordedOptions(settings recordstore.Settings) recordresults.OpenOptions {
	return recordresults.OpenOptions{
		Prefix: "records", ConnectionName: "fixture", Settings: settings, RecordedKinds: true,
		Register: func(*recordresults.Registry) error { return nil },
	}
}

var _ = Describe("a kind a RecordSink recorded, served through the profile engine", func() {
	It("pages every recorded row of one stream past the read's own cap, by offset and by cursor", func() {
		results := recordresultstest.OpenResults(recordedOptions(recordresultstest.LocalSettings(recordstore.BackendSQLite)))
		recordedRows(results, "recorded-live", "run-1:sent", 250)
		recordedRows(results, "recorded-live-other", "run-2:sent", 3)
		handler := serveResults(results.Registry)

		first, header := recordedPage(handler, "stream=run-1:sent&limit=100&sort=seq&order=asc")
		Expect(header.Get("X-Total-Count")).To(Equal("250"))
		Expect(first).To(HaveLen(100))
		Expect(first[0]["id"]).To(BeEquivalentTo(1))

		offset, _ := recordedPage(handler, "stream=run-1:sent&limit=100&offset=200&sort=seq&order=asc")
		Expect(offset).To(HaveLen(50))
		Expect(offset[49]["id"]).To(BeEquivalentTo(250))

		cursored, header := recordedPage(handler, "stream=run-1:sent&limit=100&sort=seq&order=asc&cursor="+url.QueryEscape(header.Get("X-Next-Cursor")))
		Expect(header.Get("X-Total-Count")).To(Equal("250"))
		Expect(cursored[0]["id"]).To(BeEquivalentTo(101))
	})

	It("serves a store reopened after its recording closed, with the stream the reader names", func() {
		settings := recordresultstest.LocalSettings(recordstore.BackendSQLite)
		recording, err := recordresults.Open(recordedOptions(settings))
		Expect(err).ToNot(HaveOccurred())
		recordedRows(recording, "recorded-reopen", "run-1:sent", 120)
		Expect(recording.Close()).To(Succeed())

		reopened := recordresultstest.OpenResults(recordedOptions(settings))
		rows, header := recordedPage(serveResults(reopened.Registry), "stream=run-1:sent&limit=100&offset=100&sort=seq&order=asc")

		Expect(header.Get("X-Total-Count")).To(Equal("120"))
		Expect(rows).To(HaveLen(20))
		Expect(rows[0]).To(And(HaveKeyWithValue("id", BeEquivalentTo(101)), HaveKeyWithValue("system.unique.id", "suid"), Not(HaveKey("stream_id"))))
	})
})
