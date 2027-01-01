package fsstore_test

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	cloudaws "github.com/flanksource/commons-db/cloud/aws"
	"github.com/flanksource/commons-db/cloud/aws/s3test"
	"github.com/flanksource/commons-db/fs"
	"github.com/flanksource/commons-db/lease"
	"github.com/flanksource/commons-db/recordstore/chunklog"
	"github.com/flanksource/commons-db/recordstore/chunklog/fsstore"
	"github.com/flanksource/commons-db/recordstore/ndjson"
	"github.com/flanksource/commons-db/recordstore/recordstoretest"
)

// openS3 is a store over an in-process S3.
func openS3(options s3test.Options) (*fsstore.Store, *s3test.Server) {
	GinkgoHelper()
	server := s3test.New(options)
	DeferCleanup(server.Close)
	session, err := server.Session()
	Expect(err).NotTo(HaveOccurred())
	return fsstore.NewS3(fs.S3FSOptions{Bucket: s3test.Bucket, Session: session, S3: cloudaws.S3Options{PathStyle: true}}), server
}

var _ = Describe("a store over an in-process S3", func() {
	storeBehaviour(func() (chunklog.Store, string) {
		store, _ := openS3(s3test.Options{Page: 2})
		return store, ""
	}, atomicFencing)

	It("sends one request for a Put", func(ctx SpecContext) {
		store, server := openS3(s3test.Options{})
		Expect(store.Put(ctx, "a", strings.NewReader("x"))).To(Succeed())
		Expect(server.Count(s3test.Put)).To(Equal(1))
		Expect(server.Count(s3test.Head)).To(BeZero())
	})

	It("stops listing when its caller does", func(ctx SpecContext) {
		listing, cancel := context.WithCancel(ctx)
		store, _ := openS3(s3test.Options{Fault: func(r s3test.Request) s3test.Fault {
			if r.Operation == s3test.List {
				cancel()
			}
			return s3test.None
		}})
		_, err := store.List(listing, "logs/")
		Expect(err).To(MatchError(context.Canceled))
	})
})

// fixedClock is a writer's clock a spec sets.
type fixedClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fixedClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *fixedClock) set(seconds int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = time.Unix(seconds, 0)
}

var _ = Describe("a tail over a listing that is not a snapshot", func() {
	It("waits for the chunk a page missed instead of skipping its rows for good", func(ctx SpecContext) {
		const stream = "run-1"
		ref := chunklog.StreamRef{Kind: recordstoretest.Kind, Stream: stream}
		var between func()
		store, _ := openS3(s3test.Options{Page: 1, Fault: func(r s3test.Request) s3test.Fault {
			if r.Operation == s3test.List && r.After != "" && between != nil {
				run := between
				between = nil
				run()
			}
			return s3test.None
		}})
		writer := func(node string) (*chunklog.Writer, *fixedClock) {
			clk, dir := &fixedClock{now: time.Unix(1000, 0)}, GinkgoT().TempDir()
			local, err := ndjson.New(ndjson.Options{Dir: filepath.Join(dir, "local"), Schema: recordstoretest.Schema, MaxBytes: 1 << 20, KeepStreams: 10, TTL: 1000 * time.Hour, Now: clk.Now})
			Expect(err).NotTo(HaveOccurred())
			w, err := chunklog.NewWriter(chunklog.WriterOptions{
				Local: local, Schema: recordstoretest.Schema, Dir: dir, Store: store, Prefix: "logs", Node: node, Ack: localAck, FlushInterval: time.Hour, FlushBytes: 1 << 20, Now: clk.Now,
			})
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(w.Close)
			return w, clk
		}
		ship := func(w *chunklog.Writer, n int) {
			_, err := w.Append(ctx, stream, recordstoretest.Kind, recordstoretest.SampleRows(n, n))
			Expect(err).NotTo(HaveOccurred())
			Expect(w.Flush(ctx)).To(Succeed())
		}
		late, lateClock := writer("late")
		lateClock.set(2000)
		ship(late, 1)
		lateClock.set(2500)
		ship(late, 2)
		slow, slowClock := writer("slow")
		// Once the first page is read, slow ships one chunk that sorts inside
		// that page and one that sorts after it.
		between = func() {
			slowClock.set(1500)
			ship(slow, 3)
			slowClock.set(3000)
			ship(slow, 4)
		}

		reader, err := chunklog.NewReader(chunklog.ReaderOptions{Store: store, Prefix: "logs"})
		Expect(err).NotTo(HaveOccurred())
		delivered := map[string]int{}
		collect := func(row chunklog.Row, _ *chunklog.Cursor) error {
			delivered[row.Seq.Node+"/"+string(rune('0'+row.Seq.Local))]++
			return nil
		}
		cursor, err := reader.Read(ctx, ref, chunklog.Cursor{}, collect)
		Expect(err).NotTo(HaveOccurred())
		locker, err := lease.NewFile(GinkgoT().TempDir(), lease.Options{Scope: "chunklog"})
		Expect(err).NotTo(HaveOccurred())
		compactor, err := chunklog.NewCompactor(ctx, chunklog.CompactorOptions{Store: store, Prefix: "logs", Node: "c1", Tiers: []chunklog.Tier{{}}, Lease: locker, LeaseKey: "c", Interval: time.Hour})
		Expect(err).NotTo(HaveOccurred())
		_, err = compactor.Pass(ctx)
		Expect(err).NotTo(HaveOccurred())
		_, err = reader.Read(ctx, ref, cursor, collect)
		Expect(err).NotTo(HaveOccurred())
		Expect(delivered).To(Equal(map[string]int{"late/1": 1, "late/2": 1, "slow/1": 1, "slow/2": 1}))
	})
})

// localAck lets a spec decide when rows are shipped.
func localAck(string) chunklog.Ack { return chunklog.AckLocal }
