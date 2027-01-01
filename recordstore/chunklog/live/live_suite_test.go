package live_test

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/lease"
	"github.com/flanksource/commons-db/recordstore/chunklog"
	"github.com/flanksource/commons-db/recordstore/ndjson"
	"github.com/flanksource/commons-db/recordstore/recordstoretest"
)

func TestLive(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Record Store Chunklog Live Suite")
}

const prefix = "logs"

var ref = chunklog.StreamRef{Kind: recordstoretest.Kind, Stream: "run-1"}

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newWriter(store chunklog.Store, node string, now func() time.Time) *chunklog.Writer {
	GinkgoHelper()
	dir := GinkgoT().TempDir()
	local, err := ndjson.New(ndjson.Options{Dir: filepath.Join(dir, "local"), Schema: recordstoretest.Schema, MaxBytes: 64 << 20, KeepStreams: 100, TTL: 1000 * time.Hour, Now: now})
	Expect(err).NotTo(HaveOccurred())
	writer, err := chunklog.NewWriter(chunklog.WriterOptions{
		Local: local, Schema: recordstoretest.Schema, Dir: dir, Store: store, Prefix: prefix, Node: node,
		Ack: localAck, FlushInterval: time.Hour, FlushBytes: 1 << 20, Now: now,
	})
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(writer.Close)
	return writer
}

func ship(ctx context.Context, writer *chunklog.Writer, first, last int) {
	GinkgoHelper()
	_, err := writer.Append(ctx, ref.Stream, ref.Kind, recordstoretest.SampleRows(first, last))
	Expect(err).NotTo(HaveOccurred())
	Expect(writer.Flush(ctx)).To(Succeed())
}

func compact(ctx context.Context, store chunklog.Store, now func() time.Time, tiers []chunklog.Tier) {
	GinkgoHelper()
	locker, err := lease.NewFile(GinkgoT().TempDir(), lease.Options{Scope: "chunklog", RetryInterval: 10 * time.Millisecond})
	Expect(err).NotTo(HaveOccurred())
	compactor, err := chunklog.NewCompactor(ctx, chunklog.CompactorOptions{
		Store: store, Prefix: prefix, Node: "c1", Tiers: tiers, Lease: locker, LeaseKey: "compactor", Interval: time.Hour, Now: now,
	})
	Expect(err).NotTo(HaveOccurred())
	_, err = compactor.Pass(ctx)
	Expect(err).NotTo(HaveOccurred())
}

// localAck lets a spec decide when rows are shipped.
func localAck(string) chunklog.Ack { return chunklog.AckLocal }
