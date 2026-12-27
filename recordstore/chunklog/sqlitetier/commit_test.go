package sqlitetier_test

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/recordstore/chunklog"
	"github.com/flanksource/commons-db/recordstore/chunklog/sqlitetier"
)

// lostReplyStore creates the first sqlite manifest, runs after, then reports
// err, or that the manifest already existed.
type lostReplyStore struct {
	chunklog.Store
	err   error
	after func(key string)
	lost  bool
}

func (s *lostReplyStore) PutIfAbsent(ctx context.Context, key string, body io.Reader) (bool, error) {
	created, err := s.Store.PutIfAbsent(ctx, key, body)
	if s.lost || err != nil || !strings.Contains(key, "/_sqlite/") {
		return created, err
	}
	s.lost = true
	if s.after != nil {
		s.after(key)
	}
	return false, s.err
}

var _ = Describe("a sqlite generation whose reply is lost", func() {
	var (
		clk   *clock
		store *chunklog.DirStore
	)
	BeforeEach(func(ctx SpecContext) {
		var err error
		clk = &clock{now: time.Date(2026, 1, 1, 0, 10, 0, 0, time.UTC)}
		store, err = chunklog.NewDirStore(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		ship(ctx, newWriter(store, "n1", clk.Now), samples, 1, 3)
		compact(ctx, store, clk.Now)
	})

	DescribeTable("is known by its content, so its dbs are kept", func(ctx SpecContext, reply error) {
		lossy := &lostReplyStore{Store: store, err: reply}
		Expect(newBuilder(ctx, lossy, clk.Now, sqlitetier.Tier{Name: "full"}).Pass(ctx, hold(ctx), samples)).To(Succeed())
		Expect(lossy.lost).To(BeTrue())

		manifest, err := sqlitetier.Latest(ctx, store, prefix, "full")
		Expect(err).NotTo(HaveOccurred())
		Expect(values(ctx, openPartition(ctx, store, manifest.Partitions[0].Key), `SELECT count(*) FROM sample`)).To(Equal([]string{"3"}))
	},
		Entry("as an error", errors.New("connection reset")),
		Entry("as already existing", nil),
	)

	It("leaves no db in a store without conditional create", func(ctx SpecContext) {
		err := newBuilder(ctx, unconditionalStore{Store: store}, clk.Now, sqlitetier.Tier{Name: "full"}).Pass(ctx, hold(ctx), samples)
		Expect(err).To(MatchError(chunklog.ErrConditionalUnsupported))
		Expect(store.List(ctx, sqlitetier.Dir(prefix, "full"))).To(BeEmpty())
	})

	It("keeps its dbs when a later generation, which may name them, has replaced the manifest", func(ctx SpecContext) {
		lossy := &lostReplyStore{Store: store, after: func(key string) {
			Expect(store.Delete(ctx, key)).To(Succeed())
		}}
		err := newBuilder(ctx, lossy, clk.Now, sqlitetier.Tier{Name: "full"}).Pass(ctx, hold(ctx), samples)
		Expect(err).To(MatchError(chunklog.ErrNotFound))
		Expect(err).NotTo(MatchError(sqlitetier.ErrLostRace))
		Expect(store.List(ctx, sqlitetier.Dir(prefix, "full"))).To(ConsistOf(HaveSuffix(".db")))
	})
})

// secondListStore runs before ahead of the second listing of the tier: after a
// pass read the latest generation, and before it cleans up.
type secondListStore struct {
	chunklog.Store
	before func()
	lists  int
}

func (s *secondListStore) List(ctx context.Context, prefix string) ([]string, error) {
	if strings.Contains(prefix, "/_sqlite/") {
		if s.lists++; s.lists == 2 {
			s.before()
		}
	}
	return s.Store.List(ctx, prefix)
}

var _ = Describe("a sqlite tier pass that fell behind", func() {
	var (
		clk    *clock
		store  *chunklog.DirStore
		writer *chunklog.Writer
		hourly = sqlitetier.Tier{Name: "full", Partition: time.Hour}
	)
	fold := func(ctx context.Context, on chunklog.Store, ref chunklog.StreamRef) error {
		GinkgoHelper()
		return newBuilder(ctx, on, clk.Now, hourly).Pass(ctx, hold(ctx), ref)
	}
	add := func(ctx context.Context, ref chunklog.StreamRef, first, last int) {
		GinkgoHelper()
		ship(ctx, writer, ref, first, last)
		compact(ctx, store, clk.Now)
	}
	count := func(ctx context.Context, kind string) []string {
		GinkgoHelper()
		manifest, err := sqlitetier.Latest(ctx, store, prefix, "full")
		Expect(err).NotTo(HaveOccurred())
		var out []string
		for _, partition := range manifest.Partitions {
			db := openPartition(ctx, store, partition.Key)
			if len(values(ctx, db, "SELECT name FROM sqlite_master WHERE type = 'view' AND name = '"+kind+"'")) > 0 {
				out = append(out, values(ctx, db, "SELECT count(*) FROM "+kind)...)
			}
		}
		return out
	}
	BeforeEach(func(ctx SpecContext) {
		var err error
		clk = &clock{now: time.Date(2026, 1, 1, 0, 10, 0, 0, time.UTC)}
		store, err = chunklog.NewDirStore(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		writer = newWriter(store, "n1", clk.Now)
		add(ctx, samples, 1, 3)
		Expect(fold(ctx, store, samples)).To(Succeed())
	})

	It("deletes nothing when it takes the freed name of an old generation", func(ctx SpecContext) {
		add(ctx, samples, 4, 5)
		late := &raceStore{Store: store, before: func() {
			clk.Advance(time.Hour)
			for row := 1; row <= 2; row++ {
				add(ctx, keyed, row, row)
				Expect(fold(ctx, store, keyed)).To(Succeed())
			}
		}}
		Expect(fold(ctx, late, samples)).To(MatchError(sqlitetier.ErrLostRace))
		Expect(count(ctx, samples.Kind)).To(Equal([]string{"3"}))
		Expect(count(ctx, keyed.Kind)).To(Equal([]string{"2"}))

		Expect(fold(ctx, store, samples)).To(Succeed())
		Expect(count(ctx, samples.Kind)).To(Equal([]string{"5"}))
		keys, err := store.List(ctx, sqlitetier.Dir(prefix, "full"))
		Expect(err).NotTo(HaveOccurred())
		Expect(keys).To(ConsistOf(HaveSuffix(".manifest.json"), HaveSuffix(".db"), HaveSuffix(".db")))
	})

	It("deletes nothing of a generation committed since it looked", func(ctx SpecContext) {
		add(ctx, samples, 4, 5)
		behind := &secondListStore{Store: store, before: func() {
			Expect(fold(ctx, store, samples)).To(Succeed())
			clk.Advance(24 * time.Hour)
		}}
		Expect(fold(ctx, behind, samples)).To(MatchError(sqlitetier.ErrLostRace))
		Expect(count(ctx, samples.Kind)).To(Equal([]string{"5"}))
	})
})

type unconditionalStore struct{ chunklog.Store }

func (unconditionalStore) PutIfAbsent(context.Context, string, io.Reader) (bool, error) {
	return false, chunklog.ErrConditionalUnsupported
}
