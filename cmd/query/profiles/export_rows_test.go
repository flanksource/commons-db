package profiles

import (
	"context"
	"io"
	"runtime"
	"strings"

	"github.com/flanksource/commons-db/query"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("WriteRows", func() {
	It("escapes markup in column names and values in an HTML file", func() {
		const markup = `<script>alert("x")</script><img src=x onerror=alert(1)>`
		var file strings.Builder
		_, err := WriteRows(context.Background(), &file, RowsExport{
			Format: "html", Columns: []query.ColumnDef{{Name: "id"}, {Name: "<b>name"}},
			Rows: query.Rows(query.SlicePages([]query.Row{{"id": markup, "<b>name": markup}})),
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(file.String()).To(ContainSubstring("&lt;script&gt;"))
		Expect(file.String()).NotTo(ContainSubstring(`<script>alert`))
		Expect(file.String()).NotTo(ContainSubstring("<img src=x"))
		Expect(file.String()).NotTo(ContainSubstring("<b>"))
	})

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
