package engine_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/lease"
	"github.com/flanksource/commons-db/recordstore/chunklog"
	"github.com/flanksource/commons-db/recordstore/chunklog/engine"
	"github.com/flanksource/commons-db/recordstore/chunklog/live"
	"github.com/flanksource/commons-db/recordstore/chunklog/sqlitetier"
	"github.com/flanksource/commons-db/recordstore/ndjson"
	"github.com/flanksource/commons-db/recordstore/recordstoretest"
)

func TestEngine(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Record Store Chunklog Engine Suite")
}

const (
	prefix = "logs"
	tier   = "all"
)

var ref = chunklog.StreamRef{Kind: recordstoretest.Kind, Stream: "run-1"}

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

func newReader(store chunklog.Store) *chunklog.Reader {
	GinkgoHelper()
	reader, err := chunklog.NewReader(chunklog.ReaderOptions{Store: store, Prefix: prefix})
	Expect(err).NotTo(HaveOccurred())
	return reader
}

// newCompactor builds a compactor whose passes fold every stream into the
// sqlite tier.
func newCompactor(ctx context.Context, store chunklog.Store, now func() time.Time, partition time.Duration) *chunklog.Compactor {
	GinkgoHelper()
	builder, err := sqlitetier.New(ctx, sqlitetier.Options{Store: store, Prefix: prefix, Reader: newReader(store), Dir: GinkgoT().TempDir(), Now: now},
		sqlitetier.Tier{Name: tier, Partition: partition, Schema: recordstoretest.Schema})
	Expect(err).NotTo(HaveOccurred())
	locker, err := lease.NewFile(GinkgoT().TempDir(), lease.Options{Scope: "chunklog", RetryInterval: 10 * time.Millisecond})
	Expect(err).NotTo(HaveOccurred())
	compactor, err := chunklog.NewCompactor(ctx, chunklog.CompactorOptions{
		Store: store, Prefix: prefix, Node: "c1", Tiers: []chunklog.Tier{{}}, Lease: locker, LeaseKey: "compactor",
		Interval: time.Hour, Now: now, Hooks: []chunklog.PassHook{builder.Pass},
	})
	Expect(err).NotTo(HaveOccurred())
	return compactor
}

func newEngine(store chunklog.Store, liveStore *live.Store) *engine.Engine {
	GinkgoHelper()
	e, err := engine.New(engine.Options{
		Store: store, Prefix: prefix, Tier: tier, Schema: recordstoretest.Schema,
		CacheDir: GinkgoT().TempDir(), CacheBytes: 64 << 20, Live: liveStore,
	})
	Expect(err).NotTo(HaveOccurred())
	return e
}

// localAck lets a spec decide when rows are shipped.
func localAck(string) chunklog.Ack { return chunklog.AckLocal }
