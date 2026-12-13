package ordered_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/flanksource/clicky/cache/ordered"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/ndjson"
	orderedstore "github.com/flanksource/commons-db/recordstore/ordered"
	"github.com/flanksource/commons-db/recordstore/recordstoretest"
	"github.com/flanksource/commons-db/recordstore/sqlite"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestOrderedRecordstore(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Ordered recordstore")
}

const stream = "session-1"

func orderedSource(backend recordstore.PageReader) *orderedstore.Source[string] {
	source, err := orderedstore.New(backend, func(_ int64, row recordstore.Row) (ordered.Record[string], error) {
		name, ok := row["name"].(string)
		if !ok {
			return ordered.Record[string]{}, fmt.Errorf("name must be a string")
		}
		return ordered.Record[string]{Cursor: ordered.Cursor{ID: name}, Value: name}, nil
	})
	Expect(err).NotTo(HaveOccurred())
	return source
}

func pageThrough(ctx context.Context, backend recordstore.PageReader, expected [3]int64) {
	source := orderedSource(backend)
	page, err := source.Read(ctx, ordered.ReadRequest{Partition: stream, Limit: 2})
	Expect(err).NotTo(HaveOccurred())
	Expect(page.Generation).NotTo(BeEmpty())
	Expect(page.TotalKnown).To(BeTrue())
	Expect(page.Total).To(Equal(int64(len(expected))))
	Expect(page.Rows).To(HaveLen(2))
	Expect(page.Rows[0].Cursor.Order).To(Equal(expected[1]))
	Expect(page.Rows[1].Cursor.Order).To(Equal(expected[2]))

	earlier, err := source.Read(ctx, ordered.ReadRequest{Partition: stream, Generation: page.Generation, Before: &page.Rows[0].Cursor, Limit: 2})
	Expect(err).NotTo(HaveOccurred())
	Expect(earlier.Rows).To(HaveLen(1))
	Expect(earlier.Rows[0].Cursor.Order).To(Equal(expected[0]))

	later, err := source.Read(ctx, ordered.ReadRequest{Partition: stream, After: &earlier.Rows[0].Cursor, Limit: 2})
	Expect(err).NotTo(HaveOccurred())
	Expect(later).To(Equal(page))
	_, err = source.Read(ctx, ordered.ReadRequest{Partition: stream, Generation: "prior", Before: &page.Rows[0].Cursor, Limit: 2})
	Expect(err).To(MatchError(ordered.ErrGenerationChanged))
}

var _ = Describe("Read-only ordered recordstore", func() {
	It("pages SQLite by sequence through sparse rows without declaring schema", func(ctx SpecContext) {
		path := filepath.Join(GinkgoT().TempDir(), "records.sqlite")
		writer, err := sqlite.Open(sqlite.Options{Path: path, Schema: recordstoretest.Schema, SweepInterval: time.Hour})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(writer.Close)
		_, err = writer.Append(ctx, stream, recordstoretest.ReplacingKind, recordstoretest.SampleRows(1, 3))
		Expect(err).NotTo(HaveOccurred())
		_, err = writer.Append(ctx, stream, recordstoretest.ReplacingKind, recordstoretest.SampleRows(2, 2))
		Expect(err).NotTo(HaveOccurred())

		reader, err := sqlite.OpenPageReader(sqlite.PageReaderOptions{
			Path: path,
			Schema: func(kind string) (recordstore.KindSchema, error) {
				schema, err := recordstoretest.Schema(kind)
				schema.Columns = append(schema.Columns, query.ColumnDef{Name: "added_later", Type: query.ColumnTypeString})
				return schema, err
			},
		})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(reader.Close)
		Expect(reflect.TypeOf(reader).NumMethod()).To(Equal(2))
		pageThrough(ctx, reader, [3]int64{1, 3, 4})
	})

	It("rejects a missing SQLite catalog without creating storage", func() {
		dir := filepath.Join(GinkgoT().TempDir(), "missing")
		_, err := sqlite.OpenPageReader(sqlite.PageReaderOptions{Path: filepath.Join(dir, "records.sqlite"), Schema: recordstoretest.Schema})
		Expect(err).To(HaveOccurred())
		_, err = os.Stat(dir)
		Expect(os.IsNotExist(err)).To(BeTrue())
	})

	It("opens a missing NDJSON directory without creating storage", func(ctx SpecContext) {
		dir := filepath.Join(GinkgoT().TempDir(), "missing")
		reader, err := ndjson.OpenPageReader(ndjson.PageReaderOptions{Dir: dir})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(reader.Close)
		_, err = reader.ReadPage(ctx, stream, recordstore.PageRequest{Limit: 2})
		Expect(err).To(MatchError(recordstore.ErrNotFound))
		_, err = os.Stat(dir)
		Expect(os.IsNotExist(err)).To(BeTrue())
	})

	DescribeTable("pages NDJSON without modifying expired streams", func(ctx SpecContext, sealed string) {
		dir := GinkgoT().TempDir()
		now := time.Now()
		writer, err := ndjson.New(ndjson.Options{
			Dir: dir, Schema: recordstoretest.Schema, MaxBytes: 1 << 20, KeepStreams: 10,
			TTL: time.Hour, Now: func() time.Time { return now }, Sealed: sealed,
		})
		Expect(err).NotTo(HaveOccurred())
		_, err = writer.Append(ctx, stream, recordstoretest.Kind, recordstoretest.SampleRows(1, 3))
		Expect(err).NotTo(HaveOccurred())
		if sealed != "" {
			Expect(writer.Seal(ctx, stream)).To(Succeed())
		}
		reader, err := ndjson.OpenPageReader(ndjson.PageReaderOptions{Dir: dir, Now: func() time.Time { return now }})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(reader.Close)
		Expect(reflect.TypeOf(reader).NumMethod()).To(Equal(2))
		pageThrough(ctx, reader, [3]int64{1, 2, 3})

		data, err := writer.File(ctx, stream)
		Expect(err).NotTo(HaveOccurred())
		meta := filepath.Join(dir, recordstoretest.Kind, stream+".meta.json")
		now = now.Add(2 * time.Hour)
		page, err := orderedSource(reader).Read(ctx, ordered.ReadRequest{Partition: stream, Limit: 2})
		Expect(err).NotTo(HaveOccurred())
		Expect(page).To(Equal(ordered.Page[string]{}))
		_, err = os.Stat(data)
		Expect(err).NotTo(HaveOccurred())
		_, err = os.Stat(meta)
		Expect(err).NotTo(HaveOccurred())
	}, Entry("plain", ""), Entry("sealed", "gzip"))
})
