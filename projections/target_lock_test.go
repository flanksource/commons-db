package projections

import (
	"context"
	"os"
	"path/filepath"
	"sync"

	ginkgo "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type lockWaitContext struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

// Only a failed TryAcquire takes the path that listens for cancellation.
func (c *lockWaitContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

var _ = ginkgo.Describe("a target being applied to", func() {
	ginkgo.It("lets a waiter on a symlink cancel while the target is still held", func() {
		dir := ginkgo.GinkgoT().TempDir()
		target := writeProjectionTestFile(dir, "target.yaml", "entries: []\n")
		alias := filepath.Join(dir, "alias.yaml")
		Expect(os.Symlink(target, alias)).To(Succeed())

		unlock, err := lockTarget(context.Background(), target)
		Expect(err).NotTo(HaveOccurred())
		defer unlock()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		waiter := &lockWaitContext{Context: ctx, waiting: make(chan struct{})}
		acquired := make(chan error, 1)
		go func() {
			release, err := lockTarget(waiter, alias)
			if err == nil {
				release()
			}
			acquired <- err
		}()
		Eventually(waiter.waiting).Should(BeClosed())
		cancel()
		Eventually(acquired).Should(Receive(MatchError(context.Canceled)))
	})

	ginkgo.It("must exist", func() {
		_, err := lockTarget(context.Background(), filepath.Join(ginkgo.GinkgoT().TempDir(), "none.yaml"))
		Expect(err).To(MatchError(os.ErrNotExist))
	})
})
