package shell

import (
	"bytes"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Streaming redaction", func() {
	It("redacts values split across writes", func() {
		var output bytes.Buffer
		writer := newRedactingWriter(&output, []string{"split-sensitive-value"})

		_, err := writer.Write([]byte("before split-sensi"))
		Expect(err).ToNot(HaveOccurred())
		Expect(output.String()).To(Equal("before "))
		_, err = writer.Write([]byte("tive-value after"))
		Expect(err).ToNot(HaveOccurred())
		Expect(output.String()).To(Equal("before [REDACTED] after"))
		Expect(writer.Close()).To(Succeed())
	})

	DescribeTable("uses the longest matching value even when writes end at a shorter match", func(next, expected string) {
		var output bytes.Buffer
		writer := newRedactingWriter(&output, []string{"token", "token-long"})
		_, err := writer.Write([]byte("before token"))
		Expect(err).NotTo(HaveOccurred())
		Expect(output.String()).To(Equal("before "))
		_, err = writer.Write([]byte(next))
		Expect(err).NotTo(HaveOccurred())
		Expect(writer.Close()).To(Succeed())
		Expect(output.String()).To(Equal("before " + expected))
	},
		Entry("longer match", "-long after", "[REDACTED] after"),
		Entry("shorter match", " after", "[REDACTED] after"),
		Entry("shorter match at EOF", "", "[REDACTED]"),
	)

	It("flushes a trailing partial match at EOF", func() {
		var output bytes.Buffer
		writer := newRedactingWriter(&output, []string{"secret"})
		_, err := writer.Write([]byte("before sec"))
		Expect(err).NotTo(HaveOccurred())
		Expect(output.String()).To(Equal("before "))
		Expect(writer.Close()).To(Succeed())
		Expect(output.String()).To(Equal("before sec"))
	})
})
