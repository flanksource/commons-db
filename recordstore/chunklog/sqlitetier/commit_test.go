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
