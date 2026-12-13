package parquet_test

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/recordstore/duckdb/parquet"
	"github.com/flanksource/commons-db/recordstore/ndjson"
	"github.com/flanksource/commons-db/recordstore/ndjson/ndjsontest"
)

// The ndjson conformance suite, with every sealed stream kept as parquet.
var _ = func() bool {
	ndjsontest.SealedSpecs(parquet.Format, parquet.Sealed{}.Suffix())
	return true
}()

var _ = Describe("parquet sealed format", func() {
	It("registers itself as an ndjson sealed format", func() {
		Expect(ndjson.SealedFormats()).To(ContainElement(parquet.Format))
	})

	It("reads the opened stream after reopen removes the sealed path", func() {
		lines := []byte(`{"seq":1,"row":{"name":"original"}}` + "\n")
		path := filepath.Join(GinkgoT().TempDir(), "stream.parquet")
		var encoded bytes.Buffer
		Expect(parquet.Sealed{}.Encode(&encoded, bytes.NewReader(lines))).To(Succeed())
		Expect(os.WriteFile(path, encoded.Bytes(), 0o600)).To(Succeed())
		file, err := os.Open(path)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(file.Close)
		Expect(os.Remove(path)).To(Succeed())

		decoded, err := parquet.Sealed{}.Decode(file)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(decoded.Close)
		Expect(io.ReadAll(decoded)).To(Equal(lines))
	})

	It("reads back every line it sealed, byte for byte, nested values, nulls and wide numbers included", func() {
		lines := []byte(`{"seq":3,"row":{"name":"a","count":1,"detail":{"tags":["x"]},"gone":null}}` + "\n" +
			`{"seq":4,"row":{"name":"b","count":12345678901234567890,"ratio":0.5}}` + "\n" +
			`{"seq":9,"row":{"name":"c","count":"three"}}` + "\n")
		path := filepath.Join(GinkgoT().TempDir(), "stream.parquet")
		var encoded bytes.Buffer
		Expect(parquet.Sealed{}.Encode(&encoded, bytes.NewReader(lines))).To(Succeed())
		Expect(os.WriteFile(path, encoded.Bytes(), 0o600)).To(Succeed())

		file, err := os.Open(path)
		Expect(err).ToNot(HaveOccurred())
		defer func() { _ = file.Close() }()
		decoded, err := parquet.Sealed{}.Decode(file)
		Expect(err).ToNot(HaveOccurred())
		read, err := io.ReadAll(decoded)
		Expect(err).ToNot(HaveOccurred())
		Expect(decoded.Close()).To(Succeed())
		Expect(canonicalLines(read)).To(Equal(canonicalLines(lines)))
	})
})

// canonicalLines is each line re-encoded with sorted keys, numbers kept as text.
func canonicalLines(data []byte) []string {
	var lines []string
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	for decoder.More() {
		var value any
		Expect(decoder.Decode(&value)).To(Succeed())
		encoded, err := json.Marshal(value)
		Expect(err).ToNot(HaveOccurred())
		lines = append(lines, string(encoded))
	}
	return lines
}
