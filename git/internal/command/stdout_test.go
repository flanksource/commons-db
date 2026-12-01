// Tests that a git Run given a writer streams its output there rather than holding it in memory.
package command

import (
	"bytes"
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("a git given a writer for its output", func() {
	It("writes its output there, and returns none", func() {
		var stdout bytes.Buffer
		result, err := Run(context.Background(), Options{Args: []string{"version"}, Stdout: &stdout})
		Expect(err).NotTo(HaveOccurred(), result.Stderr)
		Expect(stdout.String()).To(HavePrefix("git version "))
		Expect(result.Output).To(BeEmpty())
	})
})
