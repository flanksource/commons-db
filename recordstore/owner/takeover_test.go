// Specs for a takeover that fails part way: the process must not act as the
// owner without the lock, and must try again.
package owner_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/owner"
	"github.com/flanksource/commons-db/recordstore/recordstoretest"
	"github.com/flanksource/commons-db/recordstore/sqlite"
)

// brittleBackend fails its first promotions.
type brittleBackend struct {
	*sqlite.Backend
	failures *atomic.Int32
}

func (b brittleBackend) Promote(ctx context.Context) error {
	if b.failures.Add(-1) >= 0 {
		return errors.New("disk is busy")
	}
	return b.Backend.Promote(ctx)
}

var _ = Describe("a takeover that fails", func() {
	var (
		ctx      context.Context
		path     string
		failures atomic.Int32
	)
	open := func() *owner.Store[brittleBackend] {
		store, err := owner.OpenUnshared(ctx, owner.Options[brittleBackend]{
			Path: path, Store: sqlite.VersionedPath(path), CatalogVersion: sqlite.CatalogVersion, StartWait: 5 * time.Second, Poll: 50 * time.Millisecond,
			Open: func(_ context.Context, readOnly bool, submit recordstore.Submitter) (brittleBackend, error) {
				backend, err := sqlite.Open(sqlite.Options{Path: path, Schema: recordstoretest.Schema, TTL: recordstoretest.TTL, SweepInterval: time.Hour, ReadOnly: readOnly, Submit: submit})
				return brittleBackend{backend, &failures}, err
			},
		})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(store.Close)
		return store
	}
	BeforeEach(func() {
		ctx = context.Background()
		path = filepath.Join(GinkgoT().TempDir(), "records.sqlite")
		failures.Store(0)
	})

	It("is tried again until it succeeds", func() {
		first, second := open(), open()
		failures.Store(2)
		Expect(first.Close()).To(Succeed())
		Eventually(second.Role, 10*time.Second).Should(Equal(owner.RoleOwner))
		backend, err := second.Backend()
		Expect(err).NotTo(HaveOccurred())
		_, err = backend.Append(ctx, "run-1", recordstoretest.Kind, recordstoretest.SampleRows(1, 1))
		Expect(err).NotTo(HaveOccurred())
	})

	It("never reports the owner role without holding the lock when its ready state cannot be written", func() {
		// Set before the stores open and reset after they close, so none reads
		// it while it changes.
		var armed atomic.Bool
		refused := make(chan struct{})
		owner.SetStateFault(func(state owner.State) error {
			if state.Phase == owner.PhaseReady && armed.CompareAndSwap(true, false) {
				close(refused)
				return errors.New("no space left on device")
			}
			return nil
		})
		DeferCleanup(owner.SetStateFault, func(owner.State) error { return nil })
		first, second := open(), open()
		armed.Store(true)
		Expect(first.Close()).To(Succeed())
		Eventually(refused, 10*time.Second).Should(BeClosed())
		Eventually(second.Role, 10*time.Second).Should(Equal(owner.RoleOwner))
		held, err := owner.Active(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(held).To(BeTrue(), "the owner role comes with the lock")
	})
})
