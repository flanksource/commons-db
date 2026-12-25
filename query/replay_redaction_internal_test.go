package query

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("sanitizeReplayHeaders", func() {
	It("masks every credential header, whatever its case, and keeps the rest", func() {
		Expect(sanitizeReplayHeaders(map[string]string{
			"authorization":        "fake",
			"X-Amz-Security-Token": "fake",
			"x-api-key":            "fake",
			"Content-Type":         "application/json",
			"idempotency-key":      "run-1",
		})).To(Equal(map[string]string{
			"authorization":        "********",
			"X-Amz-Security-Token": "********",
			"x-api-key":            "********",
			"Content-Type":         "application/json",
			"idempotency-key":      "run-1",
		}))
	})
})
