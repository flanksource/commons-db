package sqlite

import (
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Linux publication staging", func() {
	It("publishes via a sealed tmpfs batch and leaves no staging data", func(ctx SpecContext) {
		root, err := os.MkdirTemp("/dev/shm", "managed-sqlite-")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(os.RemoveAll, root)
		opts := testManaged(filepath.Join(GinkgoT().TempDir(), "db"))
		opts.SpoolDir = root
		opts.SpoolThreshold = 1
		owner, err := OpenManaged(ctx, opts)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(owner.Close)
		client, err := OpenManaged(ctx, opts)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(client.Close)
		Expect(client.Call(ctx, "append", appendPayload("1", "spooled"))).To(Equal([]byte("spooled")))
		Expect(os.ReadDir(owner.opts.SpoolDir)).To(BeEmpty())
		Expect(checkTmpfs(root, 1<<62)).To(MatchError(ContainSubstring("insufficient")))
	})
})
