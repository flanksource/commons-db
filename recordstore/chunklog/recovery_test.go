package chunklog_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/recordstore/chunklog"
	"github.com/flanksource/commons-db/recordstore/ndjson"
	"github.com/flanksource/commons-db/recordstore/recordstoretest"
)

type slowUpload struct {
	chunklog.Store
	during func()
}

func (s *slowUpload) Put(ctx context.Context, key string, body io.Reader) error {
	if s.during != nil {
		s.during()
		s.during = nil
	}
	return s.Store.Put(ctx, key, body)
}

type cleanupStore struct {
	chunklog.Store
	failure error
}

func (s *cleanupStore) Delete(ctx context.Context, key string) error {
	if strings.Contains(key, "/t0/") && s.failure != nil {
		return s.failure
	}
	return s.Store.Delete(ctx, key)
}

type announcements []chunklog.Event

func (a *announcements) Publish(_ context.Context, e chunklog.Event) error {
	*a = append(*a, e)
	return nil
}

type setup func() error

func (s setup) Subscribe(ctx context.Context, _ func(chunklog.Event), ready func()) error {
	if err := s(); err != nil {
		return err
	}
	ready()
	<-ctx.Done()
	return nil
}

var _ = Describe("chunklog recovery", func() {
	It("keeps rows appended during an upload longer than local retention", func(ctx SpecContext) {
		clk, dir := newClock(), GinkgoT().TempDir()
		store := &slowUpload{Store: newStore()}
		local, err := ndjson.New(ndjson.Options{Dir: filepath.Join(dir, "local"), Schema: recordstoretest.Schema, MaxBytes: 64 << 20, KeepStreams: 100, TTL: recordstoretest.TTL, Now: clk.Now})
		Expect(err).NotTo(HaveOccurred())
		writer, err := chunklog.NewWriter(chunklog.WriterOptions{
			Local: local, Schema: recordstoretest.Schema, Dir: dir, Store: store, Prefix: prefix, Node: "n1",
			Ack: localAck, FlushInterval: time.Hour, FlushBytes: 1 << 20, Now: clk.Now, LocalRetention: time.Minute,
		})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(writer.Close)
		appendRows(ctx, writer, 1, 1)
		store.during = func() {
			clk.Advance(time.Second)
			appendRows(ctx, writer, 2, 2)
			clk.Advance(2 * time.Minute)
		}
		Expect(writer.Flush(ctx)).To(Succeed())
		Expect(writer.Flush(ctx)).To(Succeed())
		rows, _ := read(ctx, newReader(store), chunklog.Cursor{})
		Expect(identities(rows)).To(Equal([]string{"n1/1", "n1/2"}))
	})

	It("reads a row shipped during subscription setup even without an event", func(ctx SpecContext) {
		store := newStore()
		writer := newWriter(store, "n1", time.Now, nil)
		appendRows(ctx, writer, 1, 1)
		reader, err := chunklog.NewReader(chunklog.ReaderOptions{Store: store, Prefix: prefix, Events: setup(func() error { return writer.Flush(ctx) })})
		Expect(err).NotTo(HaveOccurred())
		tail, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		var got []chunklog.Row
		Expect(reader.Tail(tail, ref, chunklog.Cursor{}, func(row chunklog.Row, _ *chunklog.Cursor) error {
			got = append(got, row)
			cancel()
			return nil
		})).To(Succeed())
		Expect(identities(got)).To(Equal([]string{"n1/1"}))
	})

	It("returns a subscription setup failure without waiting for a poll", func(ctx SpecContext) {
		failure := errors.New("cannot subscribe")
		reader, err := chunklog.NewReader(chunklog.ReaderOptions{Store: newStore(), Events: setup(func() error { return failure })})
		Expect(err).NotTo(HaveOccurred())
		tail, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		Expect(reader.Tail(tail, ref, chunklog.Cursor{}, func(chunklog.Row, *chunklog.Cursor) error { return nil })).To(MatchError(failure))
	})

	It("counts and announces a commit despite a failed delete and retries cleanup", func(ctx SpecContext) {
		store := &cleanupStore{Store: newStore(), failure: errors.New("delete failed")}
		writer := newWriter(store, "n1", time.Now, nil)
		appendRows(ctx, writer, 1, 1)
		Expect(writer.Flush(ctx)).To(Succeed())
		var events announcements
		c := newCompactor(store, newLocker(), "c1", time.Now, sequencingOnly, func(o *chunklog.CompactorOptions) { o.Events = &events })
		result, err := c.Pass(ctx)
		Expect(errors.Is(err, store.failure)).To(BeTrue())
		Expect(result.Sequenced).To(Equal(1))
		Expect(events).To(HaveLen(1))
		Expect(events[0].Type).To(Equal(chunklog.Compacted))
		store.failure = nil
		result, err = c.Pass(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Deleted).To(Equal(1))
		Expect(events).To(HaveLen(1))
	})

	It("ignores malformed tier numbers in a prefix listing", func(ctx SpecContext) {
		store := newStore()
		dir := prefix + "/" + ref.String() + "/t1/"
		key := dir + "a-b-c-node.ndjson.zst"
		Expect(store.Put(ctx, key, strings.NewReader(""))).To(Succeed())
		Expect(store.List(ctx, dir+"a-b")).To(Equal([]string{key}))
		Expect(store.List(ctx, dir+"absent/")).To(BeEmpty())
		rows, _ := read(ctx, newReader(store), chunklog.Cursor{})
		Expect(rows).To(BeEmpty())
	})

	It("propagates a canceled row operation while Tail is active", func(ctx SpecContext) {
		store := newStore()
		writer := newWriter(store, "n1", time.Now, nil)
		appendRows(ctx, writer, 1, 1)
		Expect(writer.Flush(ctx)).To(Succeed())
		tail, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		failure := fmt.Errorf("row: %w", context.Canceled)
		err := newReader(store).Tail(tail, ref, chunklog.Cursor{}, func(chunklog.Row, *chunklog.Cursor) error { return failure })
		Expect(err).To(MatchError(failure))
	})
})
