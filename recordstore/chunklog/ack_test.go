package chunklog_test

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/recordstore/chunklog"
	"github.com/flanksource/commons-db/recordstore/recordstoretest"
)

// uploads is a store that counts its uploads, refuses them while down, and
// holds back those of a stream until released.
type uploads struct {
	chunklog.Store
	count   atomic.Int32
	down    atomic.Bool
	slow    string
	release chan struct{}
}

func (s *uploads) Put(ctx context.Context, key string, body io.Reader) error {
	if s.down.Load() {
		return errors.New("503 SlowDown")
	}
	if s.slow != "" && strings.Contains(key, "/"+s.slow+"/") {
		select {
		case <-s.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s.count.Add(1)
	return s.Store.Put(ctx, key, body)
}

var _ = Describe("a replicated append", func() {
	var (
		store  *uploads
		writer *chunklog.Writer
	)
	keyed := chunklog.StreamRef{Kind: recordstoretest.KeyedKind, Stream: "keyed"}
	BeforeEach(func() {
		store = &uploads{Store: newStore(), release: make(chan struct{})}
		var err error
		writer, err = openWriter(GinkgoT().TempDir(), func(o *chunklog.WriterOptions) { o.Store, o.Ack = store, nil })
		Expect(err).NotTo(HaveOccurred())
	})
	readAll := func(ctx context.Context, ref chunklog.StreamRef) []string {
		GinkgoHelper()
		var rows []chunklog.Row
		_, err := newReader(store).Read(ctx, ref, chunklog.Cursor{}, func(row chunklog.Row, _ *chunklog.Cursor) error {
			rows = append(rows, row)
			return nil
		})
		Expect(err).NotTo(HaveOccurred())
		return names(rows)
	}

	It("returns once its rows are in the store", func(ctx SpecContext) {
		DeferCleanup(func() { _ = writer.Close() })
		appendRows(ctx, writer, 1, 2)
		Expect(readAll(ctx, ref)).To(Equal([]string{"row-001", "row-002"}))
	})

	It("fails while the store is down, and a repeat of it waits for the first one's rows", func(ctx SpecContext) {
		DeferCleanup(func() { _ = writer.Close() })
		store.down.Store(true)
		for range 2 {
			_, err := writer.Append(ctx, keyed.Stream, keyed.Kind, recordstoretest.SampleRows(1, 1))
			Expect(err).To(MatchError(chunklog.ErrUnreplicated))
		}
		Expect(readAll(ctx, keyed)).To(BeEmpty())
		store.down.Store(false)
		result, err := writer.Append(ctx, keyed.Stream, keyed.Kind, recordstoretest.SampleRows(1, 1))
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Skipped).To(Equal(int64(1)))
		Expect(readAll(ctx, keyed)).To(HaveLen(1))
	})

	It("shares its upload with others made at once", func(ctx SpecContext) {
		DeferCleanup(func() { _ = writer.Close() })
		var wg sync.WaitGroup
		for n := range 30 {
			wg.Go(func() {
				defer GinkgoRecover()
				appendRows(ctx, writer, n+1, n+1)
			})
		}
		wg.Wait()
		Expect(readAll(ctx, ref)).To(HaveLen(30))
		Expect(store.count.Load()).To(BeNumerically("<", 15))
	})

	It("does not wait for another stream's upload", func(ctx SpecContext) {
		store.slow = "slow"
		stuck := make(chan error, 1)
		go func() {
			_, err := writer.Append(ctx, "slow", recordstoretest.Kind, recordstoretest.SampleRows(1, 1))
			stuck <- err
		}()
		Eventually(func() error { _, err := writer.Meta(ctx, "slow"); return err }).Should(Succeed())
		quick, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		_, err := writer.Append(quick, "quick", recordstoretest.Kind, recordstoretest.SampleRows(1, 1))
		Expect(err).NotTo(HaveOccurred())
		Expect(stuck).NotTo(Receive())
		close(store.release)
		Eventually(stuck).Should(Receive(BeNil()))
		Expect(writer.Close()).To(Succeed())
	})

	It("stops waiting with its context, and the rows ship later", func(ctx SpecContext) {
		store.slow = stream
		short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		defer cancel()
		_, err := writer.Append(short, stream, recordstoretest.Kind, recordstoretest.SampleRows(1, 1))
		Expect(err).To(And(MatchError(chunklog.ErrUnreplicated), MatchError(context.DeadlineExceeded)))
		close(store.release)
		Expect(writer.Close()).To(Succeed())
		Expect(readAll(ctx, ref)).To(Equal([]string{"row-001"}))
	})
})
