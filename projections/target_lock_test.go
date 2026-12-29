package projections

import (
	"os"
	"path/filepath"

	ginkgo "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = ginkgo.Describe("a target being applied to", func() {
	ginkgo.It("is held under every path that leads to it", func() {
		dir := ginkgo.GinkgoT().TempDir()
		target := writeProjectionTestFile(dir, "target.yaml", "entries: []\n")
		alias := filepath.Join(dir, "alias.yaml")
		Expect(os.Symlink(target, alias)).To(Succeed())

		unlock, err := lockTarget(target)
		Expect(err).NotTo(HaveOccurred())
		acquired := make(chan error, 1)
		go func() {
			release, err := lockTarget(alias)
			if err == nil {
				release()
			}
			acquired <- err
		}()
		Consistently(acquired, "200ms").ShouldNot(Receive())
		unlock()
		Eventually(acquired, "5s").Should(Receive(BeNil()))
	})

	ginkgo.It("must exist", func() {
		_, err := lockTarget(filepath.Join(ginkgo.GinkgoT().TempDir(), "none.yaml"))
		Expect(err).To(MatchError(os.ErrNotExist))
	})
})
