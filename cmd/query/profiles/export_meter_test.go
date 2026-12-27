package profiles

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/flanksource/commons-db/query"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("export meter", func() {
	budget := exportBudget{memory: 256 << 20, cpu: time.Minute}
	rows := func(count, columns, text int) []query.Row {
		out := make([]query.Row, count)
		for index := range out {
			out[index] = query.Row{}
			for column := range columns {
				out[index][string(rune('A'+column))] = strings.Repeat("x", text)
			}
		}
		return out
	}
	estimate := func(format string, columns, text int) int {
		return newExportMeter(format, budget).estimateFrom(rows(50, columns, text))
	}

	It("gives formats that hold nothing far more rows than those that do", func() {
		Expect(estimate("csv", 4, 10)).To(Equal(maxStreamedRows))
		Expect(estimate("excel", 20, 200)).To(BeNumerically("<", estimate("csv", 20, 200)))
		Expect(estimate("pdf", 20, 10)).To(BeNumerically("~", 200, 20))
	})

	It("gives wide rows and long text fewer rows", func() {
		Expect(estimate("pdf", 40, 10)).To(BeNumerically("<", estimate("pdf", 20, 10)))
		Expect(estimate("excel", 4, 4000)).To(BeNumerically("<", estimate("excel", 4, 1000)))
		Expect(estimate("yaml", 26, 10)).To(BeNumerically("<", maxStreamedRows))
	})

	It("counts nested values", func() {
		cells, text := rowSize(query.Row{"id": 1, "tags": []any{"ab", "c"}, "span": map[string]any{"name": "xyz"}})
		Expect([]float64{cells, text}).To(Equal([]float64{4, 6}))
	})

	It("stops when later rows are larger than the ones it estimated from", func() {
		meter := newExportMeter("excel", budget)
		small := meter.estimateFrom(rows(50, 1, 1))
		count := 0
		for _, row := range rows(1000, 1, 1<<20) {
			if !meter.Fits(row) {
				break
			}
			count++
		}
		Expect(count).To(BeNumerically("<", 100))
		Expect(count).To(BeNumerically("<", small))
	})

	It("always takes one row", func() {
		meter := newExportMeter("pdf", exportBudget{memory: 1, cpu: 1})
		Expect(meter.Fits(rows(1, 1, 10)[0])).To(BeTrue())
		Expect(meter.Fits(rows(1, 1, 10)[0])).To(BeFalse())
	})

	It("reads what a container has left, not counting its page cache", func() {
		directory := GinkgoT().TempDir()
		write := func(name, content string) {
			Expect(os.WriteFile(filepath.Join(directory, name), []byte(content), 0o600)).To(Succeed())
		}
		write("memory.max", "1000\n")
		write("memory.current", "700\n")
		write("memory.stat", "anon 500\ninactive_file 200\n")
		left, limited := containerMemory(directory)
		Expect(limited).To(BeTrue())
		Expect(left).To(BeEquivalentTo(500))

		write("memory.max", "max\n")
		_, limited = containerMemory(directory)
		Expect(limited).To(BeFalse())
	})
})
