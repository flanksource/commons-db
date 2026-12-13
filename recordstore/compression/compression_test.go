package compression_test

import (
	"archive/zip"
	"bytes"
	"io"
	"strings"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/recordstore/compression"
)

func TestCompression(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "compression")
}

func compress(format compression.Format, content []byte) []byte {
	var buffer bytes.Buffer
	writer, err := format.NewWriter(&buffer)
	Expect(err).ToNot(HaveOccurred())
	_, err = writer.Write(content)
	Expect(err).ToNot(HaveOccurred())
	Expect(writer.Close()).To(Succeed())
	return buffer.Bytes()
}

func decompress(format compression.Format, packed []byte) ([]byte, error) {
	reader, err := format.NewReader(bytes.NewReader(packed))
	if err != nil {
		return nil, err
	}
	content, err := io.ReadAll(reader)
	if closeErr := reader.Close(); err == nil {
		err = closeErr
	}
	return content, err
}

var _ = Describe("compression formats", func() {
	lines := []byte(strings.Repeat(`{"seq":1,"row":{"name":"a","detail":"some repeated detail"}}`+"\n", 200))

	for _, format := range compression.Formats() {
		format := format
		It("round-trips content through "+string(format), func() {
			packed := compress(format, lines)
			if format != compression.None {
				Expect(len(packed)).To(BeNumerically("<", len(lines)/4))
			}
			Expect(decompress(format, packed)).To(Equal(lines))
		})

		It("round-trips empty content through "+string(format), func() {
			Expect(decompress(format, compress(format, nil))).To(BeEmpty())
		})

		It("names "+string(format)+" files by a suffix it reads back", func() {
			Expect(compression.FromName("run-1.ndjson" + format.Suffix())).To(Equal(format))
		})
	}

	for _, format := range []compression.Format{compression.Gzip, compression.Zstd, compression.Zip} {
		format := format
		It("fails loudly on a truncated "+string(format)+" file", func() {
			packed := compress(format, lines)
			_, err := decompress(format, packed[:len(packed)/2])
			Expect(err).To(HaveOccurred())
		})
	}

	It("refuses a zip holding anything but its one entry", func() {
		var buffer bytes.Buffer
		archive := zip.NewWriter(&buffer)
		for _, name := range []string{"data", "extra"} {
			_, err := archive.Create(name)
			Expect(err).ToNot(HaveOccurred())
		}
		Expect(archive.Close()).To(Succeed())
		_, err := decompress(compression.Zip, buffer.Bytes())
		Expect(err).To(MatchError(ContainSubstring(`exactly one named "data"`)))
	})

	It("refuses a zip it cannot read at an offset", func() {
		_, err := compression.Zip.NewReader(io.MultiReader(bytes.NewReader(compress(compression.Zip, lines))))
		Expect(err).To(MatchError(ContainSubstring("cannot be read at an offset")))
	})

	It("parses the formats it has and refuses others", func() {
		Expect(compression.Parse(" zstd ")).To(Equal(compression.Zstd))
		_, err := compression.Parse("brotli")
		Expect(err).To(MatchError(ContainSubstring(`"brotli"`)))
	})
})
