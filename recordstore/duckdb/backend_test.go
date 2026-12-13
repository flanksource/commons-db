package duckdb_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/duckdb"
	"github.com/flanksource/commons-db/recordstore/recordstoretest"
)

// fakeClock is the backend's clock, started at the wall clock so an expiry it
// stamps reads correctly against time.Now in the shared suite. The sweeper
// reads it too, so it is locked.
type fakeClock struct {
	mu    sync.Mutex
	now   time.Time
	reads int
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reads++
	return c.now
}

func (c *fakeClock) Reads() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reads
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// idleSweep is a sweep interval no conformance spec waits out.
const idleSweep = time.Hour

func openDuckDB(path string, clock *fakeClock, sweep time.Duration) *duckdb.Backend {
	backend, err := duckdb.Open(duckdb.Options{
		Path: path, Schema: recordstoretest.Schema, TTL: recordstoretest.TTL, Now: clock.Now, SweepInterval: sweep,
	})
	Expect(err).ToNot(HaveOccurred())
	return backend
}

var _ = Describe("duckdb backend", func() {
	recordstoretest.Conformance(func() recordstoretest.Harness {
		clock := &fakeClock{now: time.Now()}
		path := filepath.Join(GinkgoT().TempDir(), "records.duckdb")
		current := openDuckDB(path, clock, idleSweep)
		return recordstoretest.Harness{
			Backend: current, Advance: clock.Advance, Now: clock.Now, Replace: true,
			Reopen: func() recordstore.Backend {
				current = openDuckDB(path, clock, idleSweep)
				return current
			},
			Elapse: func(d time.Duration) {
				clock.Advance(d)
				Expect(current.Sweep(context.Background())).Error().ToNot(HaveOccurred())
			},
		}
	})
})

var _ = Describe("duckdb backend sweeper", func() {
	It("removes an expired stream on its own interval, without a read touching it", func() {
		ctx := context.Background()
		clock := &fakeClock{now: time.Now()}
		path := filepath.Join(GinkgoT().TempDir(), "records.duckdb")
		backend := openDuckDB(path, clock, 10*time.Millisecond)
		Expect(backend.Append(ctx, "run-1", recordstoretest.Kind, recordstoretest.SampleRows(1, 2))).Error().ToNot(HaveOccurred())
		Expect(backend.Expire(ctx, "run-1", recordstoretest.ExpiryTTL)).To(Succeed())
		clock.Advance(2 * recordstoretest.ExpiryTTL)

		reads := clock.Reads()
		Eventually(clock.Reads, 5*time.Second).Should(BeNumerically(">", reads+2), "the sweeper never swept")
		Expect(backend.Close()).To(Succeed())
		clock.Advance(-2 * recordstoretest.ExpiryTTL)
		reopened := openDuckDB(path, clock, idleSweep)
		DeferCleanup(reopened.Close)
		_, err := reopened.Meta(ctx, "run-1")
		Expect(errors.Is(err, recordstore.ErrNotFound)).To(BeTrue(), "Meta: %v", err)
	})

	It("refuses to open without a sweep interval", func() {
		_, err := duckdb.Open(duckdb.Options{Path: filepath.Join(GinkgoT().TempDir(), "records.duckdb"), Schema: recordstoretest.Schema})
		Expect(err).To(MatchError(ContainSubstring("sweep interval")))
	})
})
