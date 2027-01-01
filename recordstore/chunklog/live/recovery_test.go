package live_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/lease"
	"github.com/flanksource/commons-db/recordstore/chunklog"
	"github.com/flanksource/commons-db/recordstore/chunklog/live"
)

// gatedStore runs during before each listing while it is set, and fails the
// next failures listings.
type gatedStore struct {
	chunklog.Store
	during   atomic.Pointer[func()]
	failures atomic.Int32
}

func (s *gatedStore) List(ctx context.Context, prefix string) ([]string, error) {
	if run := s.during.Load(); run != nil {
		(*run)()
	}
	if s.failures.Add(-1) >= 0 {
		return nil, errors.New("503 SlowDown")
	}
	return s.Store.List(ctx, prefix)
}

var _ = Describe("a live store behind trouble", func() {
	var (
		clk    *clock
		store  *gatedStore
		writer *chunklog.Writer
		s      *live.Store
	)
	BeforeEach(func() {
		clk = &clock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
		base, err := chunklog.NewDirStore(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		store = &gatedStore{Store: base}
		writer = newWriter(base, "n1", clk.Now)
		reader, err := chunklog.NewReader(chunklog.ReaderOptions{Store: store, Prefix: prefix})
		Expect(err).NotTo(HaveOccurred())
		s, err = live.Open(live.Options{Path: filepath.Join(GinkgoT().TempDir(), "live.db"), Reader: reader, Now: clk.Now})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(s.Close)
	})

	It("starts over from the floor when its watermark expired, dropping the expired rows", func(ctx SpecContext) {
		pass := func() {
			locker, err := lease.NewFile(GinkgoT().TempDir(), lease.Options{Scope: "chunklog"})
			Expect(err).NotTo(HaveOccurred())
			c, err := chunklog.NewCompactor(ctx, chunklog.CompactorOptions{Store: store, Prefix: prefix, Node: "c1", Tiers: []chunklog.Tier{{}}, Expire: time.Hour, Lease: locker, LeaseKey: "c", Interval: time.Hour, Now: clk.Now})
			Expect(err).NotTo(HaveOccurred())
			_, err = c.Pass(ctx)
			Expect(err).NotTo(HaveOccurred())
		}
		ship(ctx, writer, 1, 1)
		pass()
		Expect(s.Refresh(ctx, ref)).To(Succeed())
		ship(ctx, writer, 2, 2)
		pass()
		clk.Advance(2 * time.Hour)
		ship(ctx, writer, 3, 3)
		pass()
		Expect(s.Refresh(ctx, ref)).To(Succeed())
		Expect(stored(ctx, s.DB())).To(Equal([]string{"n1/3@3"}))
	})

	It("lets other writers of its db in while it reads the store", func(ctx SpecContext) {
		ship(ctx, writer, 1, 1)
		other, err := sql.Open("sqlite", "file:"+s.Path()+"?_pragma=busy_timeout(200)&_txlock=immediate")
		Expect(err).NotTo(HaveOccurred())
		defer func() { _ = other.Close() }()
		var blocked error
		during := func() {
			if _, err := other.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS other (id INTEGER)`); err != nil {
				blocked = err
			}
		}
		store.during.Store(&during)
		Expect(s.Refresh(ctx, ref)).To(Succeed())
		Expect(blocked).NotTo(HaveOccurred())
	})

	It("keeps running through listings that fail for a while", func(ctx SpecContext) {
		ship(ctx, writer, 1, 1)
		store.failures.Store(3)
		run, cancel := context.WithCancel(ctx)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- s.Run(run, []chunklog.StreamRef{ref}, nil, 10*time.Millisecond) }()
		Eventually(func() []string { return stored(ctx, s.DB()) }, 10*time.Second).Should(HaveLen(1))
		cancel()
		Eventually(done).Should(Receive(BeNil()))
	})
})
