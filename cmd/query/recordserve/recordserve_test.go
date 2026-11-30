package recordserve_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/cmd/query/recordserve"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/recordresults"
	"github.com/flanksource/commons-db/recordstore/recordresults/recordresultstest"
)

func TestRecordServe(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Record Serve Suite")
}

var _ = Describe("Handler", func() {
	It("pages a recorded stream through its result profile", func() {
		results := recordresultstest.OpenResults(recordresults.OpenOptions{
			Prefix: "records", ConnectionName: "fixture", RecordedKinds: true,
			Settings: recordresultstest.LocalSettings(recordstore.BackendSQLite),
			Register: func(*recordresults.Registry) error { return nil },
		})
		sink, err := results.RecordSink("sent", "run-1:sent")
		Expect(err).ToNot(HaveOccurred())
		ctx := context.Background()
		Expect(sink.Open(ctx, []query.ColumnDef{{Name: "id", Type: query.ColumnTypeNumber}})).To(Succeed())
		Expect(sink.Write(ctx, []query.Row{{"id": 0}, {"id": 1}, {"id": 2}, {"id": 3}})).To(Succeed())
		Expect(sink.Close(ctx, false)).To(Succeed())
		handler, err := recordserve.Handler(results.Registry)
		Expect(err).ToNot(HaveOccurred())

		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/profile/"+url.PathEscape("records/sent")+
			"?stream="+url.QueryEscape("run-1:sent")+"&limit=2&offset=1&sort=seq&order=asc", nil))

		Expect(response.Code).To(Equal(http.StatusOK), response.Body.String())
		var rows []map[string]any
		Expect(json.Unmarshal(response.Body.Bytes(), &rows)).To(Succeed())
		Expect([]any{rows[0]["id"], rows[1]["id"], len(rows), response.Header().Get("X-Total-Count")}).To(Equal([]any{float64(1), float64(2), 2, "4"}))
	})

	It("refuses no registry", func() {
		_, err := recordserve.Handler(nil)
		Expect(err).To(MatchError(ContainSubstring("an open registry is required")))
	})
})
