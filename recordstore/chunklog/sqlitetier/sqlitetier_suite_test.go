package sqlitetier_test

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/lease"
	"github.com/flanksource/commons-db/recordstore/chunklog"
	"github.com/flanksource/commons-db/recordstore/chunklog/sqlitetier"
	"github.com/flanksource/commons-db/recordstore/ndjson"
	"github.com/flanksource/commons-db/recordstore/recordstoretest"
	"github.com/flanksource/commons-db/sqlite"
)

func TestSQLiteTier(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Record Store Chunklog SQLite Tier Suite")
}

const prefix = "logs"

var (
	samples = chunklog.StreamRef{Kind: recordstoretest.Kind, Stream: "run-1"}
	keyed   = chunklog.StreamRef{Kind: recordstoretest.KeyedKind, Stream: "run-2"}
)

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

func ship(ctx context.Context, writer *chunklog.Writer, ref chunklog.StreamRef, first, last int) {
	GinkgoHelper()
	_, err := writer.Append(ctx, ref.Stream, ref.Kind, recordstoretest.SampleRows(first, last))
	Expect(err).NotTo(HaveOccurred())
	Expect(writer.Flush(ctx)).To(Succeed())
}

func newBuilder(ctx context.Context, store chunklog.Store, now func() time.Time, tier sqlitetier.Tier) *sqlitetier.Builder {
	GinkgoHelper()
	reader, err := chunklog.NewReader(chunklog.ReaderOptions{Store: store, Prefix: prefix})
	Expect(err).NotTo(HaveOccurred())
	tier.Schema = recordstoretest.Schema
	builder, err := sqlitetier.New(ctx, sqlitetier.Options{Store: store, Prefix: prefix, Reader: reader, Dir: GinkgoT().TempDir(), Now: now}, tier)
	Expect(err).NotTo(HaveOccurred())
	return builder
}

// compact runs one compactor pass with hooks.
func compact(ctx context.Context, store chunklog.Store, now func() time.Time, hooks ...chunklog.PassHook) {
	GinkgoHelper()
	compactor, err := chunklog.NewCompactor(ctx, chunklog.CompactorOptions{
		Store: store, Prefix: prefix, Node: "c1", Tiers: []chunklog.Tier{{}}, Lease: newLocker(), LeaseKey: "compactor",
		Interval: time.Hour, Now: now, Hooks: hooks,
	})
	Expect(err).NotTo(HaveOccurred())
	_, err = compactor.Pass(ctx)
	Expect(err).NotTo(HaveOccurred())
}

func newLocker() lease.Locker {
	GinkgoHelper()
	locker, err := lease.NewFile(GinkgoT().TempDir(), lease.Options{Scope: "chunklog", RetryInterval: 10 * time.Millisecond})
	Expect(err).NotTo(HaveOccurred())
	return locker
}

func hold(ctx context.Context) lease.Lease {
	GinkgoHelper()
	held, err := newLocker().Mutex("compactor", lease.LockOptions{Holder: "c1"}).Lock(ctx)
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(held.Unlock, context.Background())
	return held
}

// openPartition downloads the db at key and opens it read-only.
func openPartition(ctx context.Context, store chunklog.Store, key string) *sql.DB {
	GinkgoHelper()
	body, err := store.Get(ctx, key)
	Expect(err).NotTo(HaveOccurred())
	path := filepath.Join(GinkgoT().TempDir(), "partition.db")
	file, err := os.Create(path)
	Expect(err).NotTo(HaveOccurred())
	_, err = io.Copy(file, body)
	Expect(errors.Join(err, file.Close(), body.Close())).To(Succeed())
	db, err := sql.Open("sqlite", sqlite.ReadOnlyDSN(path))
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(db.Close)
	return db
}

// values is the first column of every row statement returns, as text.
func values(ctx context.Context, db *sql.DB, statement string) []string {
	GinkgoHelper()
	rows, err := db.QueryContext(ctx, statement)
	Expect(err).NotTo(HaveOccurred())
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var value string
		Expect(rows.Scan(&value)).To(Succeed())
		out = append(out, value)
	}
	Expect(rows.Err()).NotTo(HaveOccurred())
	return out
}

// localAck lets a spec decide when rows are shipped.
func localAck(string) chunklog.Ack { return chunklog.AckLocal }
