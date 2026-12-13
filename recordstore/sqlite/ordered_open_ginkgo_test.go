package sqlite

import (
	"path/filepath"
	"time"

	"github.com/flanksource/commons-db/recordstore/recordstoretest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("SQLite ordered reader connection", func() {
	It("rejects schema changes at the SQLite connection", func(ctx SpecContext) {
		path := filepath.Join(GinkgoT().TempDir(), "records.sqlite")
		writer, err := Open(Options{Path: path, Schema: recordstoretest.Schema, SweepInterval: time.Hour})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(writer.Close)
		reader, err := OpenPageReader(PageReaderOptions{Path: path, Schema: recordstoretest.Schema})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(reader.Close)
		_, err = reader.(*pageReader).database.ExecContext(ctx, "CREATE TABLE unexpected_write (id INTEGER)")
		Expect(err).To(MatchError(ContainSubstring("readonly")))
	})
})
