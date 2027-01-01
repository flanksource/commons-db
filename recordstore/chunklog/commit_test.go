package chunklog_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/recordstore/chunklog"
)

// lostReplyStore creates the first head but reports that it did not, as a
// store does when the reply is lost: with err, or as already existing when the
// request was sent again. Reading a head back fails with unreadable.
type lostReplyStore struct {
	chunklog.Store
	err, unreadable error
	lost            bool
}

func (s *lostReplyStore) PutIfAbsent(ctx context.Context, key string, body io.Reader) (bool, error) {
	created, err := s.Store.PutIfAbsent(ctx, key, body)
	if s.lost || err != nil || !strings.Contains(key, "/head/") {
		return created, err
	}
	s.lost = true
	return false, s.err
}

func (s *lostReplyStore) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if s.unreadable != nil && strings.Contains(key, "/head/") {
		return nil, s.unreadable
	}
	return s.Store.Get(ctx, key)
}

var _ = Describe("a commit whose reply is lost", func() {
	DescribeTable("is known by its content, so its chunk is kept", func(ctx SpecContext, reply error) {
		clk, base, published := newClock(), newStore(), &announcements{}
		writer := newWriter(base, "n1", clk.Now, nil)
		appendRows(ctx, writer, 1, 3)
		Expect(writer.Flush(ctx)).To(Succeed())
		store := &lostReplyStore{Store: base, err: reply}
		_, err := newCompactor(store, newLocker(), "c1", clk.Now, sequencingOnly, func(o *chunklog.CompactorOptions) { o.Events = published }).Pass(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(store.lost).To(BeTrue())

		rows, _ := read(ctx, newReader(base), chunklog.Cursor{})
		Expect(identities(rows)).To(Equal([]string{"n1/1", "n1/2", "n1/3"}))
		Expect(*published).To(HaveLen(1))
	},
		Entry("as an error", errors.New("connection reset")),
		Entry("as already existing", nil),
	)

	It("keeps the chunk when the head cannot be read back", func(ctx SpecContext) {
		clk, base := newClock(), newStore()
		writer := newWriter(base, "n1", clk.Now, nil)
		appendRows(ctx, writer, 1, 3)
		Expect(writer.Flush(ctx)).To(Succeed())
		unreadable := errors.New("access denied")
		_, err := newCompactor(&lostReplyStore{Store: base, unreadable: unreadable}, newLocker(), "c1", clk.Now, sequencingOnly).Pass(ctx)
		Expect(err).To(MatchError(unreadable))

		rows, _ := read(ctx, newReader(base), chunklog.Cursor{})
		Expect(identities(rows)).To(Equal([]string{"n1/1", "n1/2", "n1/3"}))
	})
})

// lateStore holds back the head of commit at: the caller is told that the write
// failed, and land carries it out, which has no effect once another head is there.
type lateStore struct {
	chunklog.Store
	at   int
	land func()
}

func (s *lateStore) PutIfAbsent(ctx context.Context, key string, body io.Reader) (bool, error) {
	if s.land != nil || !strings.HasSuffix(key, fmt.Sprintf("/head/%019d.json", s.at)) {
		return s.Store.PutIfAbsent(ctx, key, body)
	}
	data, err := io.ReadAll(body)
	Expect(err).NotTo(HaveOccurred())
	s.land = func() {
		_, err := s.Store.PutIfAbsent(context.WithoutCancel(ctx), key, bytes.NewReader(data))
		Expect(err).NotTo(HaveOccurred())
	}
	return false, errors.New("timed out")
}

// afterListStore runs after once, when the heads were listed.
type afterListStore struct {
	chunklog.Store
	after func()
}

func (s *afterListStore) List(ctx context.Context, prefix string) ([]string, error) {
	keys, err := s.Store.List(ctx, prefix)
	if s.after != nil && strings.HasSuffix(prefix, "/"+stream+"/head/") {
		s.after()
		s.after = nil
	}
	return keys, err
}

var _ = Describe("a chunk no head names", func() {
	It("is kept, however old, while its head can still arrive", func(ctx SpecContext) {
		clk, base := newClock(), newStore()
		writer := newWriter(base, "n1", clk.Now, nil)
		appendRows(ctx, writer, 1, 3)
		Expect(writer.Flush(ctx)).To(Succeed())
		late := &lateStore{Store: base, at: 1}
		_, err := newCompactor(late, newLocker(), "c1", clk.Now, sequencingOnly).Pass(ctx)
		Expect(err).To(MatchError("stream " + ref.String() + ": timed out"))

		clk.Advance(24 * time.Hour)
		_, err = newCompactor(&afterListStore{Store: base, after: late.land}, newLocker(), "c2", clk.Now, sequencingOnly).Pass(ctx)
		Expect(err).To(MatchError(ContainSubstring("committed this stream first")))
		rows, _ := read(ctx, newReader(base), chunklog.Cursor{})
		Expect(identities(rows)).To(Equal([]string{"n1/1", "n1/2", "n1/3"}))
	})

	It("is deleted once another commit has its place", func(ctx SpecContext) {
		clk, base := newClock(), newStore()
		writer := newWriter(base, "n1", clk.Now, nil)
		appendRows(ctx, writer, 1, 3)
		Expect(writer.Flush(ctx)).To(Succeed())
		_, err := newCompactor(&lateStore{Store: base, at: 1}, newLocker(), "failed", clk.Now, sequencingOnly).Pass(ctx)
		Expect(err).To(HaveOccurred())
		compactor := newCompactor(base, newLocker(), "c2", clk.Now, sequencingOnly)
		for range 2 {
			_, err = compactor.Pass(ctx)
			Expect(err).NotTo(HaveOccurred())
		}
		keys, err := base.List(ctx, prefix)
		Expect(err).NotTo(HaveOccurred())
		Expect(keys).To(HaveLen(2))
		Expect(keys).NotTo(ContainElement(ContainSubstring("failed")))
	})

	It("is told from that of a compactor with the same node at the same time", func(ctx SpecContext) {
		clk, base := newClock(), newStore()
		writer := newWriter(base, "n1", clk.Now, nil)
		appendRows(ctx, writer, 1, 3)
		Expect(writer.Flush(ctx)).To(Succeed())
		racing := &raceStore{Store: base, before: func() {
			_, err := newCompactor(base, newLocker(), "c1", clk.Now, sequencingOnly).Pass(ctx)
			Expect(err).NotTo(HaveOccurred())
		}}
		_, err := newCompactor(racing, newLocker(), "c1", clk.Now, sequencingOnly).Pass(ctx)
		Expect(err).To(MatchError(ContainSubstring("committed this stream first")))
		rows, _ := read(ctx, newReader(base), chunklog.Cursor{})
		Expect(identities(rows)).To(Equal([]string{"n1/1", "n1/2", "n1/3"}))
	})
})

var _ = Describe("a merge that lands after its first rows expired", func() {
	var (
		clk   *clock
		base  *chunklog.DirStore
		late  *lateStore
		tiers = []chunklog.Tier{{}, {After: time.Minute, Window: time.Hour}, {After: 24 * time.Hour, Window: 24 * time.Hour}}
	)
	pass := func(ctx context.Context, on chunklog.Store, node string, tiers []chunklog.Tier, expire time.Duration) error {
		GinkgoHelper()
		_, err := newCompactor(on, newLocker(), node, clk.Now, tiers, func(o *chunklog.CompactorOptions) { o.Expire = expire }).Pass(ctx)
		return err
	}
	BeforeEach(func(ctx SpecContext) {
		clk, base = newClock(), newStore()
		late = &lateStore{Store: base, at: 3}
		writer := newWriter(base, "n1", clk.Now, nil)
		for row := 1; row <= 2; row++ {
			clk.Advance(20 * time.Minute)
			appendRows(ctx, writer, row, row)
			Expect(writer.Flush(ctx)).To(Succeed())
			Expect(pass(ctx, base, "c1", sequencingOnly, 0)).To(Succeed())
		}
		clk.Advance(22 * time.Minute)
		Expect(pass(ctx, late, "late", tiers, 0)).To(MatchError(ContainSubstring("timed out")))
		Expect(pass(ctx, base, "c2", sequencingOnly, 30*time.Minute)).To(Succeed())
	})
	onlySecond := func(ctx context.Context) {
		GinkgoHelper()
		rows, cursor := read(ctx, newReader(base), chunklog.Cursor{})
		Expect(identities(rows)).To(Equal([]string{"n1/2"}))
		Expect(cursor.Gseq).To(Equal(int64(2)))
		var committed []chunklog.Row
		Expect(newReader(base).ReadCommitted(ctx, ref, 0, func(row chunklog.Row) error {
			committed = append(committed, row)
			return nil
		})).To(Succeed())
		Expect(identities(committed)).To(Equal([]string{"n1/2"}))
	}

	It("does not bring them back", func(ctx SpecContext) {
		late.land()
		onlySecond(ctx)
	})

	It("gives way to the merge without them", func(ctx SpecContext) {
		Expect(pass(ctx, base, "c2", tiers, 0)).To(Succeed())
		late.land()
		onlySecond(ctx)
		Expect(pass(ctx, base, "c2", tiers, 0)).To(Succeed())
		onlySecond(ctx)
		keys, err := base.List(ctx, prefix)
		Expect(err).NotTo(HaveOccurred())
		Expect(keys).NotTo(ContainElement(ContainSubstring("-late.ndjson.zst")))
	})

	It("gives way to a later merge of that one", func(ctx SpecContext) {
		Expect(pass(ctx, base, "c2", tiers, 0)).To(Succeed())
		clk.Advance(72 * time.Hour)
		Expect(pass(ctx, base, "c2", tiers, 0)).To(Succeed())
		late.land()
		onlySecond(ctx)
	})
})
