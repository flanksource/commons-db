package parquetfile_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/duckdb/parquetfile"
	arrowparquet "github.com/flanksource/commons-db/recordstore/parquet"
)

func TestParquetFile(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Record Store DuckDB Parquet File Suite")
}

// rows mixes every column type the codecs write: strings, booleans, whole and
// fractional numbers, a nested value, a mixed column and a wide number, each
// as either codec reads it back.
var rows = []recordstore.Row{
	{"name": "a", "ok": true, "count": json.Number("1"), "ratio": json.Number("0.5"), "detail": map[string]any{"tags": []any{"x"}}, "mixed": "one"},
	{"name": "b", "count": json.Number("12345678901234567890"), "mixed": json.Number("2")},
	{"name": "c", "ok": false},
}

var _ = Describe("DuckDB parquet files", func() {
	ctx := context.Background()

	It("are read by the arrow-go codec as written", func() {
		path := filepath.Join(GinkgoT().TempDir(), "duckdb.parquet")
		Expect(parquetfile.Write(ctx, path, rows, nil)).To(Succeed())
		data, err := os.ReadFile(path)
		Expect(err).ToNot(HaveOccurred())
		var read []recordstore.Row
		Expect(arrowparquet.Codec{}.Decode(bytes.NewReader(data), func(row recordstore.Row) error {
			read = append(read, row)
			return nil
		})).To(Succeed())
		Expect(read).To(Equal(rows))
	})

	It("read what the arrow-go codec wrote", func() {
		var encoded bytes.Buffer
		Expect(arrowparquet.Codec{}.Encode(&encoded, rows)).To(Succeed())
		path := filepath.Join(GinkgoT().TempDir(), "arrow.parquet")
		Expect(os.WriteFile(path, encoded.Bytes(), 0o600)).To(Succeed())
		Expect(readAll(path, false)).To(Equal(rows))
	})

	It("keep a sealed stream's seqs and explicit nulls, readable by either codec", func() {
		path := filepath.Join(GinkgoT().TempDir(), "sealed.parquet")
		Expect(parquetfile.Write(ctx, path, []recordstore.Row{{"name": "a", "gone": nil}, {"name": "b"}}, []int64{4, 9})).To(Succeed())
		var seqs []int64
		var read []recordstore.Row
		Expect(parquetfile.Read(ctx, path, true, func(seq int64, row recordstore.Row) error {
			seqs, read = append(seqs, seq), append(read, row)
			return nil
		})).To(Succeed())
		Expect(seqs).To(Equal([]int64{4, 9}))
		Expect(read).To(Equal([]recordstore.Row{{"name": "a", "gone": nil}, {"name": "b"}}))

		file, err := os.Open(path)
		Expect(err).ToNot(HaveOccurred())
		defer func() { _ = file.Close() }()
		decoded, err := arrowparquet.Sealed{}.Decode(file)
		Expect(err).ToNot(HaveOccurred())
		var lines bytes.Buffer
		_, err = lines.ReadFrom(decoded)
		Expect(err).ToNot(HaveOccurred())
		Expect(lines.String()).To(Equal(`{"seq":4,"row":{"gone":null,"name":"a"}}` + "\n" + `{"seq":9,"row":{"name":"b"}}` + "\n"))
	})

	It("write a readable file for no rows", func() {
		path := filepath.Join(GinkgoT().TempDir(), "empty.parquet")
		Expect(parquetfile.Write(ctx, path, nil, nil)).To(Succeed())
		Expect(readAll(path, false)).To(BeEmpty())
	})

	It("refuse a sealed read of a file without a leading seq column", func() {
		path := filepath.Join(GinkgoT().TempDir(), "plain.parquet")
		Expect(parquetfile.Write(ctx, path, rows, nil)).To(Succeed())
		err := parquetfile.Read(ctx, path, true, func(int64, recordstore.Row) error { return nil })
		Expect(err).To(MatchError(ContainSubstring(`"seq"`)))
	})
})

func readAll(path string, sealed bool) []recordstore.Row {
	var read []recordstore.Row
	Expect(parquetfile.Read(context.Background(), path, sealed, func(_ int64, row recordstore.Row) error {
		read = append(read, row)
		return nil
	})).To(Succeed())
	return read
}
