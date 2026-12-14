package engine_test

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/recordstore/chunklog"
	"github.com/flanksource/commons-db/recordstore/chunklog/engine"
	"github.com/flanksource/commons-db/recordstore/chunklog/live"
)

var _ = Describe("engine SQL", func() {
	It("counts rows per node over partitions and the live db as the reader does", func(ctx SpecContext) {
		store, err := chunklog.NewDirStore(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		const (
			nodes   = 3
			batches = 8
			perRows = 5
		)
		writers := make([]*chunklog.Writer, nodes)
		for n := range nodes {
			writers[n] = newWriter(store, fmt.Sprintf("n%d", n+1), time.Now)
		}
		compactor := newCompactor(ctx, store, time.Now, time.Hour)

		var wg sync.WaitGroup
		for n, writer := range writers {
			wg.Go(func() {
				defer GinkgoRecover()
				for batch := range batches {
					first := (n*batches+batch)*perRows + 1
					ship(ctx, writer, first, first+perRows-1)
				}
			})
		}
		compacting, stop := context.WithCancel(ctx)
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
		stop()
		<-compacted
		_, err = compactor.Pass(ctx)
		Expect(err).NotTo(HaveOccurred())
		for n, writer := range writers {
			ship(ctx, writer, 1000+n*10, 1000+n*10+1)
		}

		reader := newReader(store)
		liveStore, err := live.Open(live.Options{Path: filepath.Join(GinkgoT().TempDir(), "live.db"), Reader: reader})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(liveStore.Close)
		Expect(liveStore.Refresh(ctx, ref)).To(Succeed())

		expected := map[string]int64{}
		_, err = reader.Read(ctx, ref, chunklog.Cursor{}, func(row chunklog.Row, _ *chunklog.Cursor) error {
			expected[row.Seq.Node]++
			return nil
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(expected).To(Equal(map[string]int64{"n1": batches*perRows + 2, "n2": batches*perRows + 2, "n3": batches*perRows + 2}))

		rows, err := newEngine(store, liveStore).SQL(ctx, engine.Range{}, `SELECT chunk_node, count(*) FROM sample GROUP BY chunk_node`)
		Expect(err).NotTo(HaveOccurred())
		defer func() { _ = rows.Close() }()
		counted := map[string]int64{}
		for rows.Next() {
			var (
				node  string
				count int64
			)
			Expect(rows.Scan(&node, &count)).To(Succeed())
			counted[node] = count
		}
		Expect(rows.Err()).NotTo(HaveOccurred())
		Expect(counted).To(Equal(expected))
	})

	It("refuses a range needing more attached databases than sqlite allows", func(ctx SpecContext) {
		limit, err := engine.AttachLimit()
		Expect(err).NotTo(HaveOccurred())
		GinkgoWriter.Printf("sqlite attach limit: %d\n", limit)
		store, err := chunklog.NewDirStore(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		now := func() time.Time { return at }
		writer := newWriter(store, "n1", now)
		for minute := range limit + 1 {
			at = at.Add(time.Minute)
			ship(ctx, writer, minute+1, minute+1)
		}
		_, err = newCompactor(ctx, store, now, time.Minute).Pass(ctx)
		Expect(err).NotTo(HaveOccurred())

		_, err = newEngine(store, nil).SQL(ctx, engine.Range{}, `SELECT count(*) FROM sample`)
		Expect(err).To(MatchError(ContainSubstring(fmt.Sprintf("needs %d attached databases", limit+1))))
		Expect(err).To(MatchError(ContainSubstring(fmt.Sprintf("at most %d; widen the sqlite tier's Partition", limit))))

		rows, err := newEngine(store, nil).SQL(ctx, engine.Range{From: at}, `SELECT count(*) FROM sample`)
		Expect(err).NotTo(HaveOccurred())
		defer func() { _ = rows.Close() }()
		Expect(rows.Next()).To(BeTrue())
		var count int
		Expect(rows.Scan(&count)).To(Succeed())
		Expect(count).To(Equal(1))
	})
})
