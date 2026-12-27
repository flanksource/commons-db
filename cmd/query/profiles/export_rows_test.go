package profiles

import (
	"context"
	"io"
	"runtime"

	"github.com/flanksource/commons-db/query"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("WriteRows", func() {
	DescribeTable("lets go of the rows once they are written", func(format string) {
		registerExportFormats()
		collected := make(chan struct{})
		func() {
			marker := new([1024]byte)
			runtime.SetFinalizer(marker, func(*[1024]byte) { close(collected) })
			_, err := WriteRows(context.Background(), io.Discard, RowsExport{
				Format: format, Columns: []query.ColumnDef{{Name: "id"}},
				Rows: query.Rows(query.SlicePages([]query.Row{{"id": 1, "marker": marker}})),
			})
			Expect(err).NotTo(HaveOccurred())
		}()
		Eventually(func() bool {
			runtime.GC()
			select {
			case <-collected:
				return true
			default:
				return false
			}
		}).Should(BeTrue())
	},
		Entry("csv", "csv"), Entry("excel", "excel"), Entry("json", "json"), Entry("yaml", "yaml"),
		Entry("ndjson", "ndjson"), Entry("markdown", "markdown"), Entry("html", "html"),
	)
})
