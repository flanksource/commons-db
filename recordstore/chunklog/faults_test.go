package chunklog_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/chunklog"
	"github.com/flanksource/commons-db/recordstore/ndjson"
	"github.com/flanksource/commons-db/recordstore/owner"
	"github.com/flanksource/commons-db/recordstore/recordstoretest"
)

// brokenEvents refuses every event.
type brokenEvents struct{}

func (brokenEvents) Publish(context.Context, chunklog.Event) error {
	return errors.New("broker is down")
}

// flakyStore fails the next failures reads.
type flakyStore struct {
	chunklog.Store
	failures atomic.Int32
}

func (s *flakyStore) List(ctx context.Context, prefix string) ([]string, error) {
	if s.failures.Add(-1) >= 0 {
		return nil, errors.New("503 SlowDown")
	}
	return s.Store.List(ctx, prefix)
}

// hangingStore never finishes an upload.
type hangingStore struct{ chunklog.Store }

func (hangingStore) Put(ctx context.Context, _ string, _ io.Reader) error {
	<-ctx.Done()
	return ctx.Err()
}

// openWriter opens a writer over dir, which a spec may open again.
func openWriter(dir string, edit func(*chunklog.WriterOptions)) (*chunklog.Writer, error) {
	GinkgoHelper()
	local, err := ndjson.New(ndjson.Options{Dir: filepath.Join(dir, "local"), Schema: recordstoretest.Schema, MaxBytes: 64 << 20, KeepStreams: 100, TTL: recordstoretest.TTL})
	Expect(err).NotTo(HaveOccurred())
	options := chunklog.WriterOptions{
		Local: local, Schema: recordstoretest.Schema, Dir: dir, Prefix: prefix, Node: "n1", Ack: localAck, FlushInterval: time.Hour, FlushBytes: 1 << 20,
	}
	edit(&options)
	return chunklog.NewWriter(options)
}

var _ = Describe("a writer whose local rows are gone before they shipped", func() {
	It("ships what follows, and the compactor does not wait for the lost rows", func(ctx SpecContext) {
		clk, store := newClock(), newStore()
		writer := newWriter(store, "n1", clk.Now, nil)
		appendRows(ctx, writer, 1, 2)
		Expect(writer.Flush(ctx)).To(Succeed())
		appendRows(ctx, writer, 3, 4)
		clk.Advance(time.Minute)
		_, err := writer.Trim(ctx, stream, clk.Now())
		Expect(err).NotTo(HaveOccurred())
		appendRows(ctx, writer, 5, 6)
		Expect(writer.Flush(ctx)).To(Succeed())
		_, err = newCompactor(store, newLocker(), "c1", clk.Now, sequencingOnly).Pass(ctx)
		Expect(err).NotTo(HaveOccurred())

		rows, cursor := read(ctx, newReader(store), chunklog.Cursor{})
		Expect(identities(rows)).To(Equal([]string{"n1/1", "n1/2", "n1/5", "n1/6"}))
		Expect(cursor.Pending).To(BeEmpty(), "every row is sequenced")
	})
})

var _ = Describe("a writer's directory", func() {
	It("is refused to a second writer while the first holds it", func() {
		dir, store := GinkgoT().TempDir(), newStore()
		first, err := openWriter(dir, func(o *chunklog.WriterOptions) { o.Store = store })
		Expect(err).NotTo(HaveOccurred())
		_, err = openWriter(dir, func(o *chunklog.WriterOptions) { o.Store = store })
		Expect(err).To(MatchError(owner.ErrLocked))
		Expect(first.Close()).To(Succeed())
		again, err := openWriter(dir, func(o *chunklog.WriterOptions) { o.Store = store })
		Expect(err).NotTo(HaveOccurred())
		Expect(again.Close()).To(Succeed())
	})

	It("ships rows appended after a crash that undid shipped ones", func(ctx SpecContext) {
		dir, store := GinkgoT().TempDir(), newStore()
		first, err := openWriter(dir, func(o *chunklog.WriterOptions) { o.Store = store })
		Expect(err).NotTo(HaveOccurred())
		appendRows(ctx, first, 1, 1)
		sidecars, err := filepath.Glob(filepath.Join(dir, "local", "*", "*.json"))
		Expect(err).NotTo(HaveOccurred())
		Expect(sidecars).To(HaveLen(1))
		unsynced, err := os.ReadFile(sidecars[0])
		Expect(err).NotTo(HaveOccurred())
		appendRows(ctx, first, 2, 3)
		Expect(first.Close()).To(Succeed())
		// The power went before the last append's sidecar reached the disk.
		Expect(os.WriteFile(sidecars[0], unsynced, 0o600)).To(Succeed())

		second, err := openWriter(dir, func(o *chunklog.WriterOptions) { o.Store = store })
		Expect(err).NotTo(HaveOccurred())
		appendRows(ctx, second, 4, 4)
		Expect(second.Close()).To(Succeed())
		rows, _ := read(ctx, newReader(store), chunklog.Cursor{})
		Expect(names(rows)).To(Equal([]string{"row-001", "row-002", "row-003", "row-004"}))
	})
})

var _ = Describe("a broker that is down", func() {
	It("does not stop a flush after its first chunk", func(ctx SpecContext) {
		store := newStore()
		writer, err := openWriter(GinkgoT().TempDir(), func(o *chunklog.WriterOptions) {
			o.Store, o.Events, o.FlushBytes = store, brokenEvents{}, 1
		})
		Expect(err).NotTo(HaveOccurred())
		appendRows(ctx, writer, 1, 3)
		Expect(writer.Flush(ctx)).To(Succeed())
		Expect(writer.Close()).To(Succeed())
		rows, _ := read(ctx, newReader(store), chunklog.Cursor{})
		Expect(rows).To(HaveLen(3))
	})

	It("does not stop merges or expiry", func(ctx SpecContext) {
		clk, store := newClock(), newStore()
		writer := newWriter(store, "n1", clk.Now, nil)
		tiers := []chunklog.Tier{{}, {Window: time.Hour}}
		compactor := newCompactor(store, newLocker(), "c1", clk.Now, tiers, func(o *chunklog.CompactorOptions) { o.Events = brokenEvents{} })
		appendRows(ctx, writer, 1, 1)
		Expect(writer.Flush(ctx)).To(Succeed())
		_, err := compactor.Pass(ctx)
		Expect(err).NotTo(HaveOccurred())
		clk.Advance(2 * time.Hour)
		appendRows(ctx, writer, 2, 2)
		Expect(writer.Flush(ctx)).To(Succeed())
		result, err := compactor.Pass(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Merged).To(Equal(1))
	})
})

var _ = Describe("a store that fails for a while", func() {
	It("does not end a tail", func(ctx SpecContext) {
		store := &flakyStore{Store: newStore()}
		writer := newWriter(store.Store, "n1", time.Now, nil)
		appendRows(ctx, writer, 1, 1)
		Expect(writer.Flush(ctx)).To(Succeed())
		store.failures.Store(3)
		tail, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		var got []chunklog.Row
		Expect(newReader(store).Tail(tail, ref, chunklog.Cursor{}, func(row chunklog.Row, _ *chunklog.Cursor) error {
			got = append(got, row)
			cancel()
			return nil
		})).To(Succeed())
		Expect(identities(got)).To(Equal([]string{"n1/1"}))
	})

	It("does not hang a writer's Close, which reports what it left unshipped", func(ctx SpecContext) {
		writer, err := openWriter(GinkgoT().TempDir(), func(o *chunklog.WriterOptions) {
			o.Store, o.CloseTimeout = hangingStore{newStore()}, 50*time.Millisecond
		})
		Expect(err).NotTo(HaveOccurred())
		appendRows(ctx, writer, 1, 1)
		closed := make(chan error, 1)
		go func() { closed <- writer.Close() }()
		Eventually(closed, 5*time.Second).Should(Receive(MatchError(context.DeadlineExceeded)))
	})
})

var _ = Describe("a stream with something the compactor cannot read", func() {
	It("sets a corrupt interim chunk aside, reports it and goes on", func(ctx SpecContext) {
		clk, store := newClock(), newStore()
		good, bad := newWriter(store, "good", clk.Now, nil), newWriter(store, "bad", clk.Now, nil)
		appendRows(ctx, bad, 1, 2)
		Expect(bad.Flush(ctx)).To(Succeed())
		keys, err := store.List(ctx, prefix)
		Expect(err).NotTo(HaveOccurred())
		Expect(store.Put(ctx, keys[0], strings.NewReader("{not json\n"))).To(Succeed())
		appendRows(ctx, good, 3, 3)
		Expect(good.Flush(ctx)).To(Succeed())
		appendRows(ctx, bad, 4, 4)
		Expect(bad.Flush(ctx)).To(Succeed())

		compactor := newCompactor(store, newLocker(), "c1", clk.Now, sequencingOnly)
		result, err := compactor.Pass(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Quarantined).To(Equal(1))
		rows, cursor := read(ctx, newReader(store), chunklog.Cursor{})
		Expect(identities(rows)).To(ConsistOf("good/1", "bad/3"))
		Expect(cursor.Pending).To(BeEmpty())
		Expect(store.List(ctx, prefix+"/"+ref.String()+"/quarantine/")).To(HaveLen(1), "the bytes are kept for a person to look at")
	})

	It("keeps a row its drop rule fails on", func(ctx SpecContext) {
		clk, store := newClock(), newStore()
		writer := newWriter(store, "n1", clk.Now, nil)
		_, err := writer.Append(ctx, stream, recordstoretest.Kind, []recordstore.Row{{"name": "a", "count": 9}, {"name": "b"}, {"name": "c", "count": 1}})
		Expect(err).NotTo(HaveOccurred())
		Expect(writer.Flush(ctx)).To(Succeed())
		tiers := []chunklog.Tier{{Drop: []recordstore.CompactRule{{Where: "row.count > 5"}}}}
		_, err = newCompactor(store, newLocker(), "c1", clk.Now, tiers).Pass(ctx)
		Expect(err).NotTo(HaveOccurred())
		rows, _ := read(ctx, newReader(store), chunklog.Cursor{})
		Expect(names(rows)).To(Equal([]string{"b", "c"}))
	})
})

var _ = Describe("a pass over a long backlog", func() {
	It("sequences at most MaxPassBytes of it, and the next passes the rest", func(ctx SpecContext) {
		clk, store := newClock(), newStore()
		writer := newWriter(store, "n1", clk.Now, nil)
		for n := range 4 {
			appendRows(ctx, writer, n+1, n+1)
			Expect(writer.Flush(ctx)).To(Succeed())
		}
		compactor := newCompactor(store, newLocker(), "c1", clk.Now, sequencingOnly, func(o *chunklog.CompactorOptions) { o.MaxPassBytes = 1 })
		for range 4 {
			result, err := compactor.Pass(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Sequenced).To(Equal(1))
		}
		rows, _ := read(ctx, newReader(store), chunklog.Cursor{})
		Expect(identities(rows)).To(Equal([]string{"n1/1", "n1/2", "n1/3", "n1/4"}))
	})
})

var _ = Describe("a stream compacted many times", func() {
	It("holds a bounded number of objects", func(ctx SpecContext) {
		clk, store := newClock(), newStore()
		writer := newWriter(store, "n1", clk.Now, nil)
		compactor := newCompactor(store, newLocker(), "c1", clk.Now, []chunklog.Tier{{}, {Window: time.Hour}}, func(o *chunklog.CompactorOptions) { o.Expire = 3 * time.Hour })
		for n := range 60 {
			appendRows(ctx, writer, n+1, n+1)
			Expect(writer.Flush(ctx)).To(Succeed())
			_, err := compactor.Pass(ctx)
			Expect(err).NotTo(HaveOccurred())
			clk.Advance(20 * time.Minute)
		}
		keys, err := store.List(ctx, prefix)
		Expect(err).NotTo(HaveOccurred())
		Expect(len(keys)).To(BeNumerically("<", 20))
	})

	It("is not aged by a compactor whose clock was ahead", func(ctx SpecContext) {
		clk, ahead, store := newClock(), newClock(), newStore()
		writer := newWriter(store, "n1", clk.Now, nil)
		ahead.Advance(365 * 24 * time.Hour)
		tiers := []chunklog.Tier{{}, {Window: time.Hour}}
		appendRows(ctx, writer, 1, 1)
		Expect(writer.Flush(ctx)).To(Succeed())
		_, err := newCompactor(store, newLocker(), "ahead", ahead.Now, sequencingOnly).Pass(ctx)
		Expect(err).NotTo(HaveOccurred())
		right := newCompactor(store, newLocker(), "right", clk.Now, tiers)
		appendRows(ctx, writer, 2, 2)
		Expect(writer.Flush(ctx)).To(Succeed())
		_, err = right.Pass(ctx)
		Expect(err).NotTo(HaveOccurred())
		clk.Advance(3 * time.Hour)
		result, err := right.Pass(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Merged).To(BeNumerically(">=", 1))
	})
})
