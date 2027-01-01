package chunklog_test

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/lease"
	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/chunklog"
	"github.com/flanksource/commons-db/recordstore/ndjson"
	"github.com/flanksource/commons-db/recordstore/recordstoretest"
)

func TestChunklog(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Record Store Chunklog Suite")
}

// clock is shared by writers and compactors, and advanced by specs.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock() *clock { return &clock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)} }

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

const (
	prefix = "logs"
	stream = "run-1"
)

var ref = chunklog.StreamRef{Kind: recordstoretest.Kind, Stream: stream}

func newStore() *chunklog.DirStore {
	GinkgoHelper()
	store, err := chunklog.NewDirStore(GinkgoT().TempDir())
	Expect(err).NotTo(HaveOccurred())
	return store
}

// newWriter opens a node's local backend and writer under a fresh directory.
func newWriter(store chunklog.Store, node string, now func() time.Time, events chunklog.Publisher) *chunklog.Writer {
	GinkgoHelper()
	dir := GinkgoT().TempDir()
	local, err := ndjson.New(ndjson.Options{Dir: filepath.Join(dir, "local"), Schema: recordstoretest.Schema, MaxBytes: 64 << 20, KeepStreams: 100, TTL: recordstoretest.TTL, Now: now})
	Expect(err).NotTo(HaveOccurred())
	writer, err := chunklog.NewWriter(chunklog.WriterOptions{
		Local: local, Schema: recordstoretest.Schema, Dir: dir, Store: store, Prefix: prefix, Node: node,
		Ack: localAck, FlushInterval: time.Hour, FlushBytes: 1 << 20, Events: events, Now: now,
	})
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(writer.Close)
	return writer
}

func newLocker() lease.Locker {
	GinkgoHelper()
	locker, err := lease.NewFile(GinkgoT().TempDir(), lease.Options{Scope: "chunklog", RetryInterval: 10 * time.Millisecond})
	Expect(err).NotTo(HaveOccurred())
	return locker
}

func newCompactor(store chunklog.Store, locker lease.Locker, node string, now func() time.Time, tiers []chunklog.Tier, edit ...func(*chunklog.CompactorOptions)) *chunklog.Compactor {
	GinkgoHelper()
	options := chunklog.CompactorOptions{
		Store: store, Prefix: prefix, Node: node, Tiers: tiers, Lease: locker, LeaseKey: "compactor",
		Interval: time.Hour, Now: now,
	}
	for _, apply := range edit {
		apply(&options)
	}
	compactor, err := chunklog.NewCompactor(context.Background(), options)
	Expect(err).NotTo(HaveOccurred())
	return compactor
}

func newReader(store chunklog.Store) *chunklog.Reader {
	GinkgoHelper()
	reader, err := chunklog.NewReader(chunklog.ReaderOptions{Store: store, Prefix: prefix, PollInterval: 10 * time.Millisecond})
	Expect(err).NotTo(HaveOccurred())
	return reader
}

// read is every row after cursor, and the cursor after them.
func read(ctx context.Context, reader *chunklog.Reader, cursor chunklog.Cursor) ([]chunklog.Row, chunklog.Cursor) {
	GinkgoHelper()
	var rows []chunklog.Row
	next, err := reader.Read(ctx, ref, cursor, func(row chunklog.Row, _ *chunklog.Cursor) error {
		rows = append(rows, row)
		return nil
	})
	Expect(err).NotTo(HaveOccurred())
	return rows, next
}

// names are the "name" field of rows, in order.
func names(rows []chunklog.Row) []string {
	out := make([]string, len(rows))
	for index, row := range rows {
		var decoded map[string]any
		Expect(json.Unmarshal(row.Data, &decoded)).To(Succeed())
		out[index] = fmt.Sprint(decoded["name"])
	}
	return out
}

func identities(rows []chunklog.Row) []string {
	out := make([]string, len(rows))
	for index, row := range rows {
		out[index] = fmt.Sprintf("%s/%d", row.Seq.Node, row.Seq.Local)
	}
	return out
}

func appendRows(ctx context.Context, writer *chunklog.Writer, first, last int) {
	GinkgoHelper()
	_, err := writer.Append(ctx, stream, recordstoretest.Kind, recordstoretest.SampleRows(first, last))
	Expect(err).NotTo(HaveOccurred())
}

var sequencingOnly = []chunklog.Tier{{}}

var _ recordstore.Backend = (*chunklog.Writer)(nil)

// localAck lets a spec decide when rows are shipped.
func localAck(string) chunklog.Ack { return chunklog.AckLocal }
