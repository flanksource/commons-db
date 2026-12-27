package chunklog_test

import (
	"context"
	"errors"
	"io"
	"strings"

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
