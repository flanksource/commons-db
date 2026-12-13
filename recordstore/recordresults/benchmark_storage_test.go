package recordresults_test

import (
	"context"
	"os"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/compression"
	"github.com/flanksource/commons-db/recordstore/recordstoretest"
)

// storedBenchmarkBytes appends benchmarkCase to a fresh source of backend,
// seals it when the backend seals, and returns the bytes it then occupies.
func storedBenchmarkBytes(backend benchmarkBackend, benchmarkCase benchmarkCase) (benchmarkSource, int64) {
	schemas := recordstore.NewSchemas()
	registerBenchmarkSchema(GinkgoT(), schemas, backend)
	source := openBenchmarkSource(GinkgoT(), backend, schemas)
	DeferCleanup(source.Close, GinkgoT())
	appendBenchmarkRows(GinkgoT(), source.backend, benchmarkRows(benchmarkCase), benchmarkCase.records)
	sealBenchmarkSource(GinkgoT(), source, backend)
	_, rows := recordstoretest.Scanned(source.backend, benchmarkStream, 0)
	Expect(rows).To(HaveLen(benchmarkCase.records))
	stored, basis, err := measureBenchmarkStorage(context.Background(), source)
	Expect(err).ToNot(HaveOccurred())
	Expect(basis).ToNot(BeEmpty())
	return source, stored
}

var _ = Describe("recordstore benchmark storage", func() {
	benchmarkCase := benchmarkCase{recordBytes: 4 << 10, records: 128}

	for _, backend := range []benchmarkBackend{
		benchmarkKVMemory, benchmarkNDJSON, benchmarkSQLite, benchmarkSQLiteCompressed,
		benchmarkNDJSONGzip, benchmarkNDJSONZstd, benchmarkNDJSONZip,
		benchmarkSQLiteSealed, benchmarkSQLiteCompressedSealed,
	} {
		backend := backend
		It("measures stored size for "+string(backend), func() {
			_, stored := storedBenchmarkBytes(backend, benchmarkCase)
			Expect(stored).To(BeNumerically(">", 0))
			Expect(compressionRatio(benchmarkCase.datasetBytes(), stored)).To(BeNumerically(">", 0))
		})
	}

	It("stores a compressed payload column in fewer bytes than a plain one", func() {
		_, plain := storedBenchmarkBytes(benchmarkSQLite, benchmarkCase)
		_, compressed := storedBenchmarkBytes(benchmarkSQLiteCompressed, benchmarkCase)
		Expect(compressed).To(BeNumerically("<", plain))
	})

	It("keeps every sealed ndjson stream in fewer bytes than the plain file", func() {
		_, plain := storedBenchmarkBytes(benchmarkNDJSON, benchmarkCase)
		for _, backend := range []benchmarkBackend{benchmarkNDJSONGzip, benchmarkNDJSONZstd, benchmarkNDJSONZip} {
			_, sealed := storedBenchmarkBytes(backend, benchmarkCase)
			Expect(sealed).To(BeNumerically("<", plain/2), "%s", backend)
		}
	})

	It("leaves a sealed sqlite file no WAL, and compresses the file itself", func() {
		source, _ := storedBenchmarkBytes(benchmarkSQLiteSealed, benchmarkCase)
		wal, err := os.Stat(source.sqlite.Path() + "-wal")
		Expect(os.IsNotExist(err) || (err == nil && wal.Size() == 0)).To(BeTrue(), "WAL %v, %v", wal, err)
		sizes, err := benchmarkCompressedFileBytes(source.sqlite.Path())
		Expect(err).ToNot(HaveOccurred())
		file, err := benchmarkSQLiteBytes(source.sqlite.Path())
		Expect(err).ToNot(HaveOccurred())
		for _, format := range []compression.Format{compression.Gzip, compression.Zstd, compression.Zip} {
			Expect(sizes[format]).To(BeNumerically("<", file), "%s", format)
		}
	})
})

func BenchmarkRecordStoreStorage(b *testing.B) {
	for _, backend := range benchmarkBackends {
		for _, benchmarkCase := range benchmarkCases() {
			b.Run(string(backend)+"/"+benchmarkCase.name(), func(b *testing.B) {
				rows := benchmarkRows(benchmarkCase)
				schemas := recordstore.NewSchemas()
				registerBenchmarkSchema(b, schemas, backend)
				source := openBenchmarkSource(b, backend, schemas)
				defer source.Close(b)
				appendBenchmarkRows(b, source.backend, rows, benchmarkCase.records)
				sealed := sealBenchmarkSource(b, source, backend)

				storedBytes, _, err := measureBenchmarkStorage(context.Background(), source)
				if err != nil {
					b.Fatalf("measure benchmark storage: %v", err)
				}
				b.ReportMetric(float64(storedBytes)/(1<<20), "storage-MiB")
				b.ReportMetric(compressionRatio(benchmarkCase.datasetBytes(), storedBytes), "compression-ratio")
				if backend.sealed() {
					b.ReportMetric(float64(sealed.Microseconds())/1000, "seal-ms")
				}
				if source.sqlite != nil && backend.sealed() {
					sizes, err := benchmarkCompressedFileBytes(source.sqlite.Path())
					if err != nil {
						b.Fatalf("compress sealed benchmark file: %v", err)
					}
					for format, size := range sizes {
						b.ReportMetric(float64(size)/(1<<20), "file-"+string(format)+"-MiB")
					}
				}
			})
		}
	}
}
