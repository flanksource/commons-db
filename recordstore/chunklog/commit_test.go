package chunklog_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/recordstore/chunklog"
)

// lostReplyStore creates the first manifest but reports that it did not, as a
// store does when the reply is lost: with err, or as already existing when the
// request was sent again. Reading a manifest back fails with unreadable.
type lostReplyStore struct {
	chunklog.Store
	err, unreadable error
	lost            bool
}

func (s *lostReplyStore) PutIfAbsent(ctx context.Context, key string, body io.Reader) (bool, error) {
	created, err := s.Store.PutIfAbsent(ctx, key, body)
	if s.lost || err != nil || !strings.HasSuffix(key, ".manifest.json") {
		return created, err
	}
	s.lost = true
	return false, s.err
}

func (s *lostReplyStore) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if s.unreadable != nil && strings.HasSuffix(key, ".manifest.json") {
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

	It("keeps the chunk when the manifest cannot be read back", func(ctx SpecContext) {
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

// lateStore holds back the first manifest: the caller is told that the write
// failed, and land carries it out.
type lateStore struct {
	chunklog.Store
	land func()
}

func (s *lateStore) PutIfAbsent(ctx context.Context, key string, body io.Reader) (bool, error) {
	if s.land != nil || !strings.HasSuffix(key, ".manifest.json") {
		return s.Store.PutIfAbsent(ctx, key, body)
	}
	data, err := io.ReadAll(body)
	Expect(err).NotTo(HaveOccurred())
	s.land = func() {
		Expect(s.Store.PutIfAbsent(context.WithoutCancel(ctx), key, bytes.NewReader(data))).To(BeTrue())
	}
	return false, errors.New("timed out")
}

// afterListStore runs after once, when a listing with chunks was taken.
type afterListStore struct {
	chunklog.Store
	after func()
}

func (s *afterListStore) List(ctx context.Context, prefix string) ([]string, error) {
	keys, err := s.Store.List(ctx, prefix)
	if s.after != nil && strings.HasSuffix(prefix, "/"+stream+"/") {
		s.after()
		s.after = nil
	}
	return keys, err
}

var _ = Describe("a chunk without a manifest", func() {
	It("is kept, however old, while its manifest can still arrive", func(ctx SpecContext) {
		clk, base := newClock(), newStore()
		writer := newWriter(base, "n1", clk.Now, nil)
		appendRows(ctx, writer, 1, 3)
		Expect(writer.Flush(ctx)).To(Succeed())
		late := &lateStore{Store: base}
		_, err := newCompactor(late, newLocker(), "c1", clk.Now, sequencingOnly).Pass(ctx)
		Expect(err).To(MatchError("stream " + ref.String() + ": timed out"))

		clk.Advance(24 * time.Hour)
		_, err = newCompactor(&afterListStore{Store: base, after: late.land}, newLocker(), "c2", clk.Now, sequencingOnly).Pass(ctx)
		Expect(err).To(MatchError(ContainSubstring("committed this range first")))
		rows, _ := read(ctx, newReader(base), chunklog.Cursor{})
		Expect(identities(rows)).To(Equal([]string{"n1/1", "n1/2", "n1/3"}))
	})

	It("is deleted once another commit has its range", func(ctx SpecContext) {
		clk, base := newClock(), newStore()
		writer := newWriter(base, "n1", clk.Now, nil)
		appendRows(ctx, writer, 1, 3)
		Expect(writer.Flush(ctx)).To(Succeed())
		_, err := newCompactor(&lateStore{Store: base}, newLocker(), "failed", clk.Now, sequencingOnly).Pass(ctx)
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
		Expect(err).To(MatchError(ContainSubstring("committed this range first")))
		rows, _ := read(ctx, newReader(base), chunklog.Cursor{})
		Expect(identities(rows)).To(Equal([]string{"n1/1", "n1/2", "n1/3"}))
	})
})
