package sqlitetier_test

import (
	"context"
	"io"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/recordstore/chunklog"
	"github.com/flanksource/commons-db/recordstore/chunklog/sqlitetier"
)

var _ = Describe("sqlite tier", func() {
	var (
		clk    *clock
		store  *chunklog.DirStore
		writer *chunklog.Writer
	)
	BeforeEach(func() {
		var err error
		clk = &clock{now: time.Date(2026, 1, 1, 0, 10, 0, 0, time.UTC)}
		store, err = chunklog.NewDirStore(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		writer = newWriter(store, "n1", clk.Now)
	})

	latest := func(ctx context.Context, tier string) sqlitetier.Manifest {
		GinkgoHelper()
		manifest, err := sqlitetier.Latest(ctx, store, prefix, tier)
		Expect(err).NotTo(HaveOccurred())
		return manifest
	}
	tierKeys := func(ctx context.Context, tier string) []string {
		GinkgoHelper()
		keys, err := store.List(ctx, sqlitetier.Dir(prefix, tier))
		Expect(err).NotTo(HaveOccurred())
		return keys
	}

	It("drains a backlog in bounded generations without another pass", func(ctx SpecContext) {
		builder := newBuilder(ctx, store, clk.Now, sqlitetier.Tier{Name: "full"})
		ship(ctx, writer, samples, 1, 1025)
		compact(ctx, store, clk.Now, builder.Pass)
		m := latest(ctx, "full")
		Expect(m.Gen).To(BeNumerically(">", 1))
		Expect(m.Watermarks[samples.String()]).To(Equal(int64(1025)))
		db := openPartition(ctx, store, m.Partitions[0].Key)
		Expect(values(ctx, db, "SELECT count(DISTINCT gseq) FROM sample")).To(Equal([]string{"1025"}))
	})

	It("builds every kind into one db of typed columns, folding a later pass in by watermark", func(ctx SpecContext) {
		builder := newBuilder(ctx, store, clk.Now, sqlitetier.Tier{Name: "full"})
		ship(ctx, writer, samples, 1, 3)
		ship(ctx, writer, keyed, 1, 2)
		compact(ctx, store, clk.Now, builder.Pass)
		first := latest(ctx, "full")
		Expect(first.Watermarks).To(Equal(map[string]int64{samples.String(): 3, keyed.String(): 2}))
		Expect(first.Partitions).To(HaveLen(1))

		ship(ctx, writer, samples, 4, 5)
		compact(ctx, store, clk.Now, builder.Pass)
		second := latest(ctx, "full")
		Expect(second.Watermarks[samples.String()]).To(Equal(int64(5)))
		Expect(tierKeys(ctx, "full")).To(ConsistOf(second.Partitions[0].Key, HaveSuffix(".manifest.json")))

		db := openPartition(ctx, store, second.Partitions[0].Key)
		Expect(values(ctx, db, `SELECT name || ':' || gseq || ':' || typeof(count) || ':' || chunk_node || '/' || chunk_seq FROM sample ORDER BY gseq`)).To(Equal([]string{
			"row-001:1:integer:n1/1", "row-002:2:integer:n1/2", "row-003:3:integer:n1/3", "row-004:4:integer:n1/4", "row-005:5:integer:n1/5",
		}))
		Expect(values(ctx, db, `SELECT name FROM keyed ORDER BY gseq`)).To(Equal([]string{"row-001", "row-002"}))
		_, err := db.ExecContext(ctx, `DELETE FROM records_sample`)
		Expect(err).To(HaveOccurred())
	})

	It("keeps only the selected kinds, rows and fields, and drops partitions past Retain", func(ctx SpecContext) {
		builder := newBuilder(ctx, store, clk.Now, sqlitetier.Tier{
			Name: "recent", Kinds: []string{samples.Kind}, Where: "row.count > 1",
			Fields: chunklog.FieldFilter{Drop: []string{"detail"}}, Partition: time.Hour, Retain: 2 * time.Hour,
		})
		ship(ctx, writer, samples, 1, 3)
		ship(ctx, writer, keyed, 1, 2)
		compact(ctx, store, clk.Now, builder.Pass)
		first := latest(ctx, "recent")
		Expect(first.Partitions).To(HaveLen(1))
		Expect(first.Partitions[0].Start).To(Equal(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano()))
		db := openPartition(ctx, store, first.Partitions[0].Key)
		Expect(values(ctx, db, `SELECT name || ':' || coalesce(detail, 'null') FROM sample ORDER BY gseq`)).To(Equal([]string{"row-002:null", "row-003:null"}))
		Expect(values(ctx, db, `SELECT name FROM sqlite_master WHERE type = 'view'`)).To(Equal([]string{samples.Kind}))

		clk.Advance(3 * time.Hour)
		ship(ctx, writer, samples, 4, 5)
		compact(ctx, store, clk.Now, builder.Pass)
		second := latest(ctx, "recent")
		Expect(second.Partitions).To(HaveLen(1))
		Expect(second.Partitions[0].Start).To(Equal(time.Date(2026, 1, 1, 3, 0, 0, 0, time.UTC).UnixNano()))
		Expect(tierKeys(ctx, "recent")).NotTo(ContainElement(first.Partitions[0].Key))
		Expect(values(ctx, openPartition(ctx, store, second.Partitions[0].Key), `SELECT name FROM sample ORDER BY gseq`)).To(Equal([]string{"row-004", "row-005"}))
	})

	It("lets only one of two racing compactors commit a generation, and the loser removes its db", func(ctx SpecContext) {
		ship(ctx, writer, samples, 1, 3)
		compact(ctx, store, clk.Now)
		rival := newBuilder(ctx, store, clk.Now, sqlitetier.Tier{Name: "full"})
		racing := &raceStore{Store: store, before: func() {
			Expect(rival.Pass(ctx, hold(ctx), samples)).To(Succeed())
		}}
		loser := newBuilder(ctx, racing, clk.Now, sqlitetier.Tier{Name: "full"})
		Expect(loser.Pass(ctx, hold(ctx), samples)).To(MatchError(sqlitetier.ErrLostRace))

		manifest := latest(ctx, "full")
		Expect(manifest.Gen).To(Equal(int64(1)))
		Expect(tierKeys(ctx, "full")).To(ConsistOf(manifest.Partitions[0].Key, HaveSuffix(".manifest.json")))
		Expect(values(ctx, openPartition(ctx, store, manifest.Partitions[0].Key), `SELECT count(*) FROM sample`)).To(Equal([]string{"3"}))
	})
})

// raceStore runs before once, just ahead of the first sqlite manifest
// commit, so a rival commits the same generation first.
type raceStore struct {
	chunklog.Store
	before func()
	once   sync.Once
}

func (s *raceStore) PutIfAbsent(ctx context.Context, key string, body io.Reader) (bool, error) {
	if strings.Contains(key, "/_sqlite/") {
		s.once.Do(s.before)
	}
	return s.Store.PutIfAbsent(ctx, key, body)
}
