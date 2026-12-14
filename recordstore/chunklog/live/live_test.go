package live_test

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/chunklog"
	"github.com/flanksource/commons-db/recordstore/chunklog/live"
)

var _ = Describe("live store", func() {
	var (
		clk    *clock
		store  *chunklog.DirStore
		writer *chunklog.Writer
	)
	BeforeEach(func() {
		var err error
		clk = &clock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
		store, err = chunklog.NewDirStore(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		writer = newWriter(store, "n1", clk.Now)
	})

	open := func(retention time.Duration) *live.Store {
		GinkgoHelper()
		reader, err := chunklog.NewReader(chunklog.ReaderOptions{Store: store, Prefix: prefix})
		Expect(err).NotTo(HaveOccurred())
		s, err := live.Open(live.Options{Path: filepath.Join(GinkgoT().TempDir(), "live.db"), Reader: reader, LocalRetention: retention, Now: clk.Now})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(s.Close)
		return s
	}

	It("stores a row shipped twice once, and fills in its gseq after compaction", func(ctx SpecContext) {
		s := open(0)
		ship(ctx, writer, 1, 2)
		keys, err := store.List(ctx, prefix)
		Expect(err).NotTo(HaveOccurred())
		shipped := readObject(ctx, store, keys[0])
		Expect(s.Refresh(ctx, ref)).To(Succeed())
		Expect(store.Put(ctx, keys[0], bytes.NewReader(shipped))).To(Succeed())
		Expect(s.Refresh(ctx, ref)).To(Succeed())
		Expect(stored(ctx, s.DB())).To(Equal([]string{"n1/1@-", "n1/2@-"}))

		compact(ctx, store, clk.Now, []chunklog.Tier{{}})
		Expect(store.Put(ctx, keys[0], bytes.NewReader(shipped))).To(Succeed())
		Expect(s.Refresh(ctx, ref)).To(Succeed())
		Expect(stored(ctx, s.DB())).To(Equal([]string{"n1/1@1", "n1/2@2"}))
	})

	It("removes the uncompacted rows a tier dropped", func(ctx SpecContext) {
		s := open(0)
		ship(ctx, writer, 1, 3)
		Expect(s.Refresh(ctx, ref)).To(Succeed())
		Expect(stored(ctx, s.DB())).To(HaveLen(3))

		compact(ctx, store, clk.Now, []chunklog.Tier{{Drop: []recordstore.CompactRule{{Where: "row.count == 2"}}}})
		Expect(s.Refresh(ctx, ref)).To(Succeed())
		Expect(stored(ctx, s.DB())).To(Equal([]string{"n1/1@1", "n1/3@3"}))
	})

	It("evicts only rows that have a gseq once they age past retention", func(ctx SpecContext) {
		s := open(time.Hour)
		ship(ctx, writer, 1, 2)
		compact(ctx, store, clk.Now, []chunklog.Tier{{}})
		ship(ctx, writer, 3, 3)
		Expect(s.Refresh(ctx, ref)).To(Succeed())
		Expect(stored(ctx, s.DB())).To(Equal([]string{"n1/1@1", "n1/2@2", "n1/3@-"}))

		clk.Advance(2 * time.Hour)
		Expect(s.Refresh(ctx, ref)).To(Succeed())
		Expect(stored(ctx, s.DB())).To(Equal([]string{"n1/3@-"}))
	})
})

// stored is every row as node/seq@gseq, "-" for a row without one.
func stored(ctx context.Context, db *sql.DB) []string {
	GinkgoHelper()
	rows, err := db.QueryContext(ctx, `SELECT node, seq, coalesce(CAST(gseq AS TEXT), '-') FROM `+live.Table+` ORDER BY node, seq`)
	Expect(err).NotTo(HaveOccurred())
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var (
			node, gseq string
			seq        int64
		)
		Expect(rows.Scan(&node, &seq, &gseq)).To(Succeed())
		out = append(out, fmt.Sprintf("%s/%d@%s", node, seq, gseq))
	}
	Expect(rows.Err()).NotTo(HaveOccurred())
	return out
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
