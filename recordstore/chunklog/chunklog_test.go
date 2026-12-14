package chunklog_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/lease"
	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/chunklog"
	"github.com/flanksource/commons-db/recordstore/ndjson"
	"github.com/flanksource/commons-db/recordstore/recordstoretest"
)

var _ = Describe("DirStore", func() {
	It("lets exactly one of several racing writers create a key", func(ctx SpecContext) {
		store := newStore()
		const writers = 8
		var (
			wg      sync.WaitGroup
			mu      sync.Mutex
			created []int
		)
		for n := range writers {
			wg.Go(func() {
				ok, err := store.PutIfAbsent(ctx, "a/b.json", strings.NewReader(fmt.Sprint(n)))
				Expect(err).NotTo(HaveOccurred())
				if ok {
					mu.Lock()
					created = append(created, n)
					mu.Unlock()
				}
			})
		}
		wg.Wait()
		Expect(created).To(HaveLen(1))
		body, err := store.Get(ctx, "a/b.json")
		Expect(err).NotTo(HaveOccurred())
		data, _ := io.ReadAll(body)
		Expect(body.Close()).To(Succeed())
		Expect(string(data)).To(Equal(fmt.Sprint(created[0])))
	})

	It("reports a missing key as ErrNotFound", func(ctx SpecContext) {
		_, err := newStore().Get(ctx, "missing")
		Expect(err).To(MatchError(chunklog.ErrNotFound))
	})
})

var _ = Describe("node identity", func() {
	It("keeps a local node stable across calls on the same directory", func() {
		dir := GinkgoT().TempDir()
		first, err := chunklog.LocalNode(dir)
		Expect(err).NotTo(HaveOccurred())
		Expect(chunklog.ValidateNode(first)).To(Succeed())
		Expect(chunklog.LocalNode(dir)).To(Equal(first))
		Expect(chunklog.LocalNode(GinkgoT().TempDir())).NotTo(Equal(first))
	})

	It("refuses a node a chunk name cannot carry", func() {
		Expect(chunklog.ValidateNode("pod/1")).To(MatchError(ContainSubstring(`"pod/1"`)))
	})
})

var _ = Describe("sequencing", func() {
	var (
		clk    *clock
		store  *chunklog.DirStore
		locker = newLocker
	)
	BeforeEach(func() {
		clk, store = newClock(), newStore()
	})

	It("serves shipped rows before compaction by node and local seq, then with gseqs after", func(ctx SpecContext) {
		writer := newWriter(store, "n1", clk.Now, nil)
		appendRows(ctx, writer, 1, 3)
		Expect(writer.Flush(ctx)).To(Succeed())
		reader := newReader(store)
		live, _ := read(ctx, reader, chunklog.Cursor{})
		Expect(identities(live)).To(Equal([]string{"n1/1", "n1/2", "n1/3"}))
		Expect(live[0].Seq.Global).To(BeZero())

		_, err := newCompactor(store, locker(), "c1", clk.Now, sequencingOnly).Pass(ctx)
		Expect(err).NotTo(HaveOccurred())
		compacted, cursor := read(ctx, newReader(store), chunklog.Cursor{})
		Expect(identities(compacted)).To(Equal([]string{"n1/1", "n1/2", "n1/3"}))
		Expect([]int64{compacted[0].Seq.Global, compacted[1].Seq.Global, compacted[2].Seq.Global}).To(Equal([]int64{1, 2, 3}))
		Expect(cursor).To(Equal(chunklog.Cursor{Gseq: 3}))
	})

	It("merges nodes by writer time and numbers later arrivals above everything committed", func(ctx SpecContext) {
		n1, n2 := newWriter(store, "n1", clk.Now, nil), newWriter(store, "n2", clk.Now, nil)
		appendRows(ctx, n1, 1, 1)
		clk.Advance(time.Second)
		appendRows(ctx, n2, 2, 2)
		clk.Advance(time.Second)
		appendRows(ctx, n1, 3, 3)
		Expect(n1.Flush(ctx)).To(Succeed())
		Expect(n2.Flush(ctx)).To(Succeed())
		compactor := newCompactor(store, locker(), "c1", clk.Now, sequencingOnly)
		_, err := compactor.Pass(ctx)
		Expect(err).NotTo(HaveOccurred())

		late := newWriter(store, "n3", func() time.Time { return clk.Now().Add(-time.Hour) }, nil)
		appendRows(ctx, late, 4, 4)
		Expect(late.Flush(ctx)).To(Succeed())
		_, err = compactor.Pass(ctx)
		Expect(err).NotTo(HaveOccurred())

		rows, _ := read(ctx, newReader(store), chunklog.Cursor{})
		Expect(names(rows)).To(Equal([]string{"row-001", "row-002", "row-003", "row-004"}))
		Expect(rows[3].Seq).To(Equal(chunklog.Seq{Global: 4, Node: "n3", Local: 1}))
	})

	It("delivers every row exactly once to a cursor resumed on a fresh reader after compaction", func(ctx SpecContext) {
		writer := newWriter(store, "n1", clk.Now, nil)
		appendRows(ctx, writer, 1, 3)
		Expect(writer.Flush(ctx)).To(Succeed())
		_, cursor := read(ctx, newReader(store), chunklog.Cursor{})
		Expect(cursor).To(Equal(chunklog.Cursor{Pending: map[string]int64{"n1": 3}}))

		appendRows(ctx, writer, 4, 5)
		Expect(writer.Flush(ctx)).To(Succeed())
		_, err := newCompactor(store, locker(), "c1", clk.Now, sequencingOnly).Pass(ctx)
		Expect(err).NotTo(HaveOccurred())

		token := cursor.Token()
		resumed, err := chunklog.ParseCursor(token)
		Expect(err).NotTo(HaveOccurred())
		rows, after := read(ctx, newReader(store), resumed)
		Expect(identities(rows)).To(Equal([]string{"n1/4", "n1/5"}))
		Expect(after).To(Equal(chunklog.Cursor{Gseq: 5}))
	})

	It("does not sequence an interim chunk shipped again after its rows were compacted", func(ctx SpecContext) {
		writer := newWriter(store, "n1", clk.Now, nil)
		appendRows(ctx, writer, 1, 2)
		Expect(writer.Flush(ctx)).To(Succeed())
		keys, err := store.List(ctx, prefix)
		Expect(err).NotTo(HaveOccurred())
		Expect(keys).To(HaveLen(1))
		shipped := readObject(ctx, store, keys[0])

		compactor := newCompactor(store, locker(), "c1", clk.Now, sequencingOnly)
		_, err = compactor.Pass(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(store.Put(ctx, keys[0], bytes.NewReader(shipped))).To(Succeed())
		result, err := compactor.Pass(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Sequenced).To(BeZero())

		rows, _ := read(ctx, newReader(store), chunklog.Cursor{})
		Expect(identities(rows)).To(Equal([]string{"n1/1", "n1/2"}))
		Expect(store.List(ctx, prefix+"/"+ref.Kind+"/"+stream+"/t0/")).To(BeEmpty())
	})

	It("skips a pass while another compactor holds the lease", func(ctx SpecContext) {
		shared := locker()
		held, err := shared.Mutex("compactor", lease.LockOptions{Holder: "other"}).Lock(ctx)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(held.Unlock, context.Background())
		result, err := newCompactor(store, shared, "c1", clk.Now, sequencingOnly).Pass(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Held).To(BeFalse())
	})
})

var _ = Describe("tiers", func() {
	It("drops rows leaving gseq gaps, then merges and strips fields once a window ages", func(ctx SpecContext) {
		clk, store := newClock(), newStore()
		tiers := []chunklog.Tier{
			{Drop: []recordstore.CompactRule{{Where: "row.count == 2"}}},
			{After: time.Hour, Window: time.Hour, Fields: chunklog.FieldFilter{Drop: []string{"detail"}}},
		}
		writer := newWriter(store, "n1", clk.Now, nil)
		compactor := newCompactor(store, newLocker(), "c1", clk.Now, tiers)
		appendRows(ctx, writer, 1, 3)
		Expect(writer.Flush(ctx)).To(Succeed())
		_, err := compactor.Pass(ctx)
		Expect(err).NotTo(HaveOccurred())
		rows, _ := read(ctx, newReader(store), chunklog.Cursor{})
		Expect(names(rows)).To(Equal([]string{"row-001", "row-003"}))
		Expect(rows[1].Seq.Global).To(Equal(int64(3)))
		Expect(string(rows[0].Data)).To(ContainSubstring(`"detail"`))

		clk.Advance(3 * time.Hour)
		result, err := compactor.Pass(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Merged).To(Equal(2))
		rows, cursor := read(ctx, newReader(store), chunklog.Cursor{})
		Expect(names(rows)).To(Equal([]string{"row-001", "row-003"}))
		Expect(string(rows[0].Data)).NotTo(ContainSubstring(`"detail"`))
		Expect(cursor.Gseq).To(Equal(int64(3)))
		keys, err := store.List(ctx, prefix)
		Expect(err).NotTo(HaveOccurred())
		Expect(keys).To(ConsistOf(And(ContainSubstring("/t1/"), HaveSuffix(".manifest.json")), And(ContainSubstring("/t2/"), HaveSuffix(".manifest.json")), And(ContainSubstring("/t2/"), HaveSuffix(".zst"))))
	})

	It("rejects size targets on merge tiers", func(ctx SpecContext) {
		_, err := chunklog.NewCompactor(ctx, chunklog.CompactorOptions{
			Store: newStore(), Node: "c1", Lease: newLocker(), LeaseKey: "k", Interval: time.Second,
			Tiers: []chunklog.Tier{{}, {Window: time.Hour, TargetBytes: 1024}},
		})
		Expect(err).To(MatchError(ContainSubstring("TargetBytes")))
	})

	It("refuses a sequencing tier that sets a window", func(ctx SpecContext) {
		_, err := chunklog.NewCompactor(ctx, chunklog.CompactorOptions{
			Store: newStore(), Node: "c1", Lease: newLocker(), LeaseKey: "k", Interval: time.Second,
			Tiers: []chunklog.Tier{{Window: time.Hour}},
		})
		Expect(err).To(MatchError(ContainSubstring("sequencing tier")))
	})
})

var _ = Describe("expiry", func() {
	It("resumes at a partial floor and keeps the allocation head", func(ctx SpecContext) {
		clk, store := newClock(), newStore()
		writer := newWriter(store, "n1", clk.Now, nil)
		c := newCompactor(store, newLocker(), "c1", clk.Now, sequencingOnly, func(o *chunklog.CompactorOptions) { o.Expire = time.Hour })
		for i := 1; i <= 3; i++ {
			appendRows(ctx, writer, i, i)
			Expect(writer.Flush(ctx)).To(Succeed())
			_, err := c.Pass(ctx)
			Expect(err).NotTo(HaveOccurred())
			if i == 1 {
				clk.Advance(2 * time.Hour)
			}
		}
		rows, cursor := read(ctx, newReader(store), chunklog.Cursor{Gseq: 1})
		Expect(identities(rows)).To(Equal([]string{"n1/2", "n1/3"}))
		Expect(cursor.Gseq).To(Equal(int64(3)))
	})

	It("removes old ranges, never reuses their gseqs and reports a cursor behind them expired", func(ctx SpecContext) {
		clk, store := newClock(), newStore()
		writer := newWriter(store, "n1", clk.Now, nil)
		compactor := newCompactor(store, newLocker(), "c1", clk.Now, sequencingOnly, func(o *chunklog.CompactorOptions) { o.Expire = time.Hour })
		appendRows(ctx, writer, 1, 2)
		Expect(writer.Flush(ctx)).To(Succeed())
		_, err := compactor.Pass(ctx)
		Expect(err).NotTo(HaveOccurred())
		_, early := read(ctx, newReader(store), chunklog.Cursor{Gseq: 1})
		Expect(early.Gseq).To(Equal(int64(2)))

		clk.Advance(2 * time.Hour)
		result, err := compactor.Pass(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Expired).To(Equal(2))
		_, err = newReader(store).Read(ctx, ref, chunklog.Cursor{Gseq: 1}, func(chunklog.Row, *chunklog.Cursor) error { return nil })
		Expect(err).To(MatchError(recordstore.ErrPageCursorExpired))

		appendRows(ctx, writer, 3, 3)
		Expect(writer.Flush(ctx)).To(Succeed())
		_, pending := read(ctx, newReader(store), chunklog.Cursor{})
		Expect(pending.Gseq).To(Equal(int64(2)))
		repeat, _ := read(ctx, newReader(store), pending)
		Expect(repeat).To(BeEmpty())
		_, err = compactor.Pass(ctx)
		Expect(err).NotTo(HaveOccurred())
		rows, _ := read(ctx, newReader(store), chunklog.Cursor{})
		Expect(rows).To(HaveLen(1))
		Expect(rows[0].Seq).To(Equal(chunklog.Seq{Global: 3, Node: "n1", Local: 3}))
	})
})

var _ = Describe("fencing", func() {
	It("rejects a delayed create even after the winner expires", func(ctx SpecContext) {
		clk, base := newClock(), newStore()
		writer := newWriter(base, "n1", clk.Now, nil)
		appendRows(ctx, writer, 1, 1)
		Expect(writer.Flush(ctx)).To(Succeed())
		rival := newCompactor(base, newLocker(), "rival", clk.Now, sequencingOnly, func(o *chunklog.CompactorOptions) { o.Expire = time.Minute })
		racing := &raceStore{Store: base, before: func() {
			_, err := rival.Pass(ctx)
			Expect(err).NotTo(HaveOccurred())
			clk.Advance(2 * time.Minute)
			result, err := rival.Pass(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Expired).To(Equal(1))
		}}
		_, err := newCompactor(racing, newLocker(), "loser", clk.Now, sequencingOnly).Pass(ctx)
		Expect(err).To(MatchError(ContainSubstring("committed this range first")))
		rows, _ := read(ctx, newReader(base), chunklog.Cursor{})
		Expect(rows).To(BeEmpty())
	})

	It("lets only one of two racing compactors commit a range, and the loser removes its chunk", func(ctx SpecContext) {
		clk, base := newClock(), newStore()
		writer := newWriter(base, "n1", clk.Now, nil)
		appendRows(ctx, writer, 1, 3)
		Expect(writer.Flush(ctx)).To(Succeed())
		rival := newCompactor(base, newLocker(), "rival", clk.Now, sequencingOnly)
		racing := &raceStore{Store: base, before: func() {
			_, err := rival.Pass(ctx)
			Expect(err).NotTo(HaveOccurred())
		}}
		_, err := newCompactor(racing, newLocker(), "loser", clk.Now, sequencingOnly).Pass(ctx)
		Expect(err).To(MatchError(ContainSubstring("committed this range first")))

		rows, _ := read(ctx, newReader(base), chunklog.Cursor{})
		Expect(identities(rows)).To(Equal([]string{"n1/1", "n1/2", "n1/3"}))
		keys, err := base.List(ctx, prefix)
		Expect(err).NotTo(HaveOccurred())
		Expect(keys).NotTo(ContainElement(ContainSubstring("loser")))
		Expect(keys).To(HaveLen(2))
	})

	It("refuses a store without conditional create unless fencing is lease-only", func(ctx SpecContext) {
		clk, base := newClock(), newStore()
		writer := newWriter(base, "n1", clk.Now, nil)
		appendRows(ctx, writer, 1, 1)
		Expect(writer.Flush(ctx)).To(Succeed())
		store := unconditionalStore{Store: base}
		_, err := newCompactor(store, newLocker(), "c1", clk.Now, sequencingOnly).Pass(ctx)
		Expect(err).To(MatchError(chunklog.ErrConditionalUnsupported))
		Expect(err).To(MatchError(ContainSubstring(string(chunklog.LeaseOnly))))

		_, err = newCompactor(store, newLocker(), "c1", clk.Now, sequencingOnly, func(o *chunklog.CompactorOptions) { o.Fencing = chunklog.LeaseOnly }).Pass(ctx)
		Expect(err).NotTo(HaveOccurred())
		rows, _ := read(ctx, newReader(base), chunklog.Cursor{})
		Expect(rows[0].Seq.Global).To(Equal(int64(1)))
	})
})

var _ = Describe("writer", func() {
	It("refuses a kind whose local seqs skip", func(ctx SpecContext) {
		writer := newWriter(newStore(), "n1", newClock().Now, nil)
		_, err := writer.Append(ctx, stream, recordstoretest.ReplacingKind, recordstoretest.SampleRows(1, 1))
		Expect(err).To(MatchError(recordstore.ErrUnsupported))
	})

	It("ships a local stream recreated after deletion above the seqs it shipped before", func(ctx SpecContext) {
		store := newStore()
		writer := newWriter(store, "n1", newClock().Now, nil)
		appendRows(ctx, writer, 1, 2)
		Expect(writer.Flush(ctx)).To(Succeed())
		Expect(writer.Delete(ctx, stream)).To(Succeed())
		appendRows(ctx, writer, 3, 4)
		Expect(writer.Flush(ctx)).To(Succeed())
		rows, _ := read(ctx, newReader(store), chunklog.Cursor{})
		Expect(identities(rows)).To(Equal([]string{"n1/1", "n1/2", "n1/3", "n1/4"}))
		Expect(names(rows)).To(Equal([]string{"row-001", "row-002", "row-003", "row-004"}))
	})

	It("resumes shipping after a restart without shipping a row twice", func(ctx SpecContext) {
		store, dir := newStore(), GinkgoT().TempDir()
		open := func() *chunklog.Writer {
			local, err := ndjson.New(ndjson.Options{Dir: filepath.Join(dir, "local"), Schema: recordstoretest.Schema, MaxBytes: 1 << 20, KeepStreams: 10, TTL: recordstoretest.TTL})
			Expect(err).NotTo(HaveOccurred())
			writer, err := chunklog.NewWriter(chunklog.WriterOptions{Local: local, Schema: recordstoretest.Schema, Dir: dir, Store: store, Prefix: prefix, Node: "n1", FlushInterval: time.Hour, FlushBytes: 1 << 20})
			Expect(err).NotTo(HaveOccurred())
			return writer
		}
		first := open()
		appendRows(ctx, first, 1, 2)
		Expect(first.Close()).To(Succeed())
		second := open()
		appendRows(ctx, second, 3, 3)
		Expect(second.Close()).To(Succeed())
		rows, _ := read(ctx, newReader(store), chunklog.Cursor{})
		Expect(identities(rows)).To(Equal([]string{"n1/1", "n1/2", "n1/3"}))

		_, err := chunklog.NewWriter(chunklog.WriterOptions{Local: &ndjson.Backend{}, Schema: recordstoretest.Schema, Dir: dir, Store: store, Node: "n2", FlushInterval: time.Hour, FlushBytes: 1})
		Expect(err).To(MatchError(ContainSubstring(`belongs to node "n1"`)))
	})
})

var _ = Describe("several writers, a compactor and a tail at once", func() {
	It("tails every row exactly once, each node in local order", func(ctx SpecContext) {
		store, bus := newStore(), chunklog.NewBus()
		const (
			nodes   = 3
			batches = 20
			perRows = 5
		)
		writers := make([]*chunklog.Writer, nodes)
		for n := range nodes {
			writers[n] = newWriter(store, fmt.Sprintf("n%d", n+1), time.Now, bus)
		}
		compactor := newCompactor(store, newLocker(), "c1", time.Now, []chunklog.Tier{{TargetBytes: 2048}})
		reader, err := chunklog.NewReader(chunklog.ReaderOptions{Store: store, Prefix: prefix, Events: bus, PollInterval: 20 * time.Millisecond})
		Expect(err).NotTo(HaveOccurred())

		var (
			mu   sync.Mutex
			seen []chunklog.Row
		)
		tailCtx, stopTail := context.WithCancel(ctx)
		tailed := make(chan error, 1)
		go func() {
			tailed <- reader.Tail(tailCtx, ref, chunklog.Cursor{}, func(row chunklog.Row, _ *chunklog.Cursor) error {
				mu.Lock()
				seen = append(seen, row)
				mu.Unlock()
				return nil
			})
		}()

		var wg sync.WaitGroup
		for n, writer := range writers {
			wg.Go(func() {
				defer GinkgoRecover()
				for batch := range batches {
					first := (n*batches+batch)*perRows + 1
					appendRows(ctx, writer, first, first+perRows-1)
					Expect(writer.Flush(ctx)).To(Succeed())
				}
			})
		}
		compacting, stopCompacting := context.WithCancel(ctx)
		compacted := make(chan struct{})
		go func() {
			defer close(compacted)
			defer GinkgoRecover()
			for compacting.Err() == nil {
				if _, err := compactor.Pass(compacting); err != nil && compacting.Err() == nil {
					Fail(err.Error())
				}
				time.Sleep(5 * time.Millisecond)
			}
		}()
		wg.Wait()
		stopCompacting()
		<-compacted
		_, err = compactor.Pass(ctx)
		Expect(err).NotTo(HaveOccurred())

		total := nodes * batches * perRows
		Eventually(func() int {
			mu.Lock()
			defer mu.Unlock()
			return len(seen)
		}).WithTimeout(10 * time.Second).Should(BeNumerically(">=", total))
		stopTail()
		Expect(<-tailed).To(Succeed())

		mu.Lock()
		defer mu.Unlock()
		Expect(seen).To(HaveLen(total))
		last := map[string]int64{}
		unique := map[string]bool{}
		for _, row := range seen {
			id := fmt.Sprintf("%s/%d", row.Seq.Node, row.Seq.Local)
			Expect(unique).NotTo(HaveKey(id))
			unique[id] = true
			Expect(row.Seq.Local).To(BeNumerically(">", last[row.Seq.Node]), "node %s out of order", row.Seq.Node)
			last[row.Seq.Node] = row.Seq.Local
		}
		final, cursor := read(ctx, newReader(store), chunklog.Cursor{})
		Expect(final).To(HaveLen(total))
		Expect(cursor.Pending).To(BeEmpty())
		for index := 1; index < len(final); index++ {
			Expect(final[index].Seq.Global).To(BeNumerically(">", final[index-1].Seq.Global))
		}
	})
})

// raceStore runs before once, just ahead of the first manifest commit, so a
// rival commits the same range first.
type raceStore struct {
	chunklog.Store
	before func()
	once   sync.Once
}

func (s *raceStore) PutIfAbsent(ctx context.Context, key string, body io.Reader) (bool, error) {
	if strings.HasSuffix(key, ".manifest.json") {
		s.once.Do(s.before)
	}
	return s.Store.PutIfAbsent(ctx, key, body)
}

type unconditionalStore struct{ chunklog.Store }

func (unconditionalStore) PutIfAbsent(context.Context, string, io.Reader) (bool, error) {
	return false, chunklog.ErrConditionalUnsupported
}

func readObject(ctx context.Context, store chunklog.Store, key string) []byte {
	GinkgoHelper()
	body, err := store.Get(ctx, key)
	Expect(err).NotTo(HaveOccurred())
	defer func() { _ = body.Close() }()
	data, err := io.ReadAll(body)
	Expect(err).NotTo(HaveOccurred())
	return data
}
