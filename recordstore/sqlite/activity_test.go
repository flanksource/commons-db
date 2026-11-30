package sqlite_test

import (
	"context"
	"path/filepath"
	"time"

	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/recordstoretest"
	"github.com/flanksource/commons-db/recordstore/sqlite"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("SQLite record activity", func() {
	It("counts committed rows once across duplicate appends, batch retries, and rollbacks", func(ctx context.Context) {
		minute := time.Now().UTC().Truncate(time.Minute)
		path := filepath.Join(GinkgoT().TempDir(), "records.sqlite")
		backend, err := sqlite.Open(sqlite.Options{
			Path: path, Schema: recordstoretest.Schema, SweepInterval: idleSweep,
			TrackIngestion: true, Now: func() time.Time { return minute.Add(time.Second) },
		})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(backend.Close)
		_, err = backend.Append(ctx, "sample", recordstoretest.KeyedKind, recordstoretest.SampleRows(1, 2))
		Expect(err).NotTo(HaveOccurred())
		batch := recordstore.Batch{ID: "sample-batch", Atomic: true, Producer: recordstore.Producer{Instance: "test"}, Entries: []recordstore.BatchEntry{
			{Op: recordstore.BatchAppend, Stream: "sample", Kind: recordstoretest.KeyedKind, Rows: recordstoretest.SampleRows(2, 3)},
		}}
		for range 2 {
			_, err = backend.AppendBatch(ctx, batch)
			Expect(err).NotTo(HaveOccurred())
		}
		batch.ID = "bad-batch"
		batch.Entries[0].Rows = recordstoretest.SampleRows(4, 4)
		batch.Entries = append(batch.Entries, recordstore.BatchEntry{Op: recordstore.BatchSeal, Stream: "missing"})
		_, err = backend.AppendBatch(ctx, batch)
		Expect(err).To(HaveOccurred())

		inventory, err := sqlite.Inspect(ctx, backend.Path(), minute)
		Expect(err).NotTo(HaveOccurred())
		Expect(inventory.Kinds).To(Equal([]sqlite.KindCount{{Kind: recordstoretest.KeyedKind, Count: 3}}))
		activity, err := sqlite.ReadActivity(ctx, backend.Path(), minute, minute.Add(time.Minute))
		Expect(err).NotTo(HaveOccurred())
		Expect(activity.Minutes).To(Equal([]sqlite.ActivityMinute{{Start: minute, Count: 3}}))
	})
})
