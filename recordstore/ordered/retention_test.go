package ordered_test

import (
	"path/filepath"
	"time"

	"github.com/flanksource/clicky/cache/ordered"
	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/ndjson"
	"github.com/flanksource/commons-db/recordstore/recordstoretest"
	"github.com/flanksource/commons-db/recordstore/sqlite"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type openStore func(dir string, now func() time.Time) (recordstore.Backend, error)

var _ = DescribeTable("Forward paging across recordstore retention",
	func(ctx SpecContext, open openStore) {
		now := time.Now().UTC()
		writer, err := open(GinkgoT().TempDir(), func() time.Time { return now })
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(writer.Close)
		_, err = writer.Append(ctx, stream, recordstoretest.Kind, recordstoretest.SampleRows(1, 2))
		Expect(err).NotTo(HaveOccurred())
		source := orderedSource(writer.(recordstore.PageReader))
		old, err := source.Read(ctx, ordered.ReadRequest{Partition: stream, Limit: 2})
		Expect(err).NotTo(HaveOccurred())
		trimBefore := now.Add(time.Second)
		now = trimBefore.Add(time.Second)
		_, err = writer.Append(ctx, stream, recordstoretest.Kind, recordstoretest.SampleRows(3, 4))
		Expect(err).NotTo(HaveOccurred())
		trimmed, err := writer.Trim(ctx, stream, trimBefore)
		Expect(err).NotTo(HaveOccurred())
		Expect(trimmed.LowSeq).To(Equal(int64(3)))

		_, err = source.Read(ctx, ordered.ReadRequest{Partition: stream, After: &old.Rows[0].Cursor, Limit: 2})
		Expect(err).To(MatchError(recordstore.ErrPageCursorExpired))
		Expect(err).To(MatchError(ordered.ErrPageCursorExpired))
		after, err := source.Read(ctx, ordered.ReadRequest{Partition: stream, After: &old.Rows[1].Cursor, Limit: 2})
		Expect(err).NotTo(HaveOccurred())
		Expect(after.Rows[0].Cursor.Order).To(Equal(trimmed.LowSeq))
	},
	Entry("SQLite", openStore(func(dir string, now func() time.Time) (recordstore.Backend, error) {
		return sqlite.Open(sqlite.Options{Path: filepath.Join(dir, "records.sqlite"), Schema: recordstoretest.Schema, Now: now, SweepInterval: time.Hour})
	})),
	Entry("NDJSON", openStore(func(dir string, now func() time.Time) (recordstore.Backend, error) {
		return ndjson.New(ndjson.Options{Dir: dir, Schema: recordstoretest.Schema, Now: now, MaxBytes: 1 << 20, KeepStreams: 1})
	})),
)
