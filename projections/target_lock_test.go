package projections

import (
	"context"
	"os"
	"path/filepath"

	ginkgo "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func targetLockUsers(path string) func() int {
	file, err := filepath.EvalSymlinks(path)
	Expect(err).NotTo(HaveOccurred())
	return func() int {
		targetLocksMu.Lock()
		defer targetLocksMu.Unlock()
		if lock := targetLocks[file]; lock != nil {
			return lock.users
		}
		return 0
	}
}

var _ = ginkgo.Describe("a target being applied to", func() {
	ginkgo.It("lets a waiter on a symlink cancel while the target is still held", func() {
		dir := ginkgo.GinkgoT().TempDir()
		target := writeProjectionTestFile(dir, "target.yaml", "entries: []\n")
		alias := filepath.Join(dir, "alias.yaml")
		Expect(os.Symlink(target, alias)).To(Succeed())

		unlock, err := lockTarget(context.Background(), target)
		Expect(err).NotTo(HaveOccurred())
		users := targetLockUsers(target)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		acquired := make(chan error, 1)
		go func() {
			release, err := lockTarget(ctx, alias)
			if err == nil {
				release()
			}
			acquired <- err
		}()
		func() {
			defer unlock()
			Eventually(users).Should(Equal(2))
			cancel()
			Eventually(acquired).Should(Receive(MatchError(context.Canceled)))
			Expect(users()).To(Equal(1))
		}()
		file, err := filepath.EvalSymlinks(target)
		Expect(err).NotTo(HaveOccurred())
		targetLocksMu.Lock()
		defer targetLocksMu.Unlock()
		Expect(targetLocks).NotTo(HaveKey(file))
	})

	ginkgo.It("must exist", func() {
		_, err := lockTarget(context.Background(), filepath.Join(ginkgo.GinkgoT().TempDir(), "none.yaml"))
		Expect(err).To(MatchError(os.ErrNotExist))
	})
})
