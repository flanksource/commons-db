// Specs for sealing a sqlite file's stream: the seal truncates the WAL, so the
// sealed rows sit in the file itself, and a replicated file stays restorable.
package sqlite_test

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/benbjohnson/litestream"
	"github.com/benbjohnson/litestream/file"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/recordstoretest"
	"github.com/flanksource/commons-db/recordstore/sqlite"
)

// walBytes is the size of path's WAL, zero when there is none.
func walBytes(path string) int64 {
	info, err := os.Stat(path + "-wal")
	if os.IsNotExist(err) {
		return 0
	}
	Expect(err).ToNot(HaveOccurred())
	return info.Size()
}

var _ = Describe("sqlite backend sealing", func() {
	var (
		ctx  context.Context
		path string
	)

	BeforeEach(func() {
		ctx = context.Background()
		path = filepath.Join(GinkgoT().TempDir(), "records.sqlite")
	})

	It("truncates the WAL, leaving every row in the file", func() {
		backend, err := sqlite.Open(sqlite.Options{Path: path, Schema: recordstoretest.Schema, TTL: time.Hour, SweepInterval: time.Hour})
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(backend.Close)
		_, err = backend.Append(ctx, "run-1", recordstoretest.Kind, recordstoretest.SampleRows(1, 200))
		Expect(err).ToNot(HaveOccurred())
		Expect(walBytes(backend.Path())).To(BeNumerically(">", 0))

		Expect(backend.Seal(ctx, "run-1")).To(Succeed())
		Expect(walBytes(backend.Path())).To(BeZero())
		seqs, _ := recordstoretest.Scanned(backend, "run-1", 0)
		Expect(seqs).To(HaveLen(200))

		By("truncating again when a sealed stream is sealed once more")
		_, err = backend.Append(ctx, "run-2", recordstoretest.Kind, recordstoretest.SampleRows(1, 10))
		Expect(err).ToNot(HaveOccurred())
		Expect(backend.Seal(ctx, "run-1")).To(Succeed())
		Expect(walBytes(backend.Path())).To(BeZero())
	})

	It("truncates the WAL for a batch that seals a stream", func() {
		backend, err := sqlite.Open(sqlite.Options{Path: path, Schema: recordstoretest.Schema, TTL: time.Hour, SweepInterval: time.Hour})
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(backend.Close)
		_, err = backend.AppendBatch(ctx, recordstore.Batch{
			ID: "b-1", Producer: recordstore.Producer{Instance: "cli-1", Seq: 1},
			Entries: []recordstore.BatchEntry{{Op: recordstore.BatchAppend, Stream: "run-1", Kind: recordstoretest.Kind, Rows: recordstoretest.SampleRows(1, 50), Seal: true}},
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(walBytes(backend.Path())).To(BeZero())
		meta, err := backend.Meta(ctx, "run-1")
		Expect(err).ToNot(HaveOccurred())
		Expect(meta.Sealed).To(BeTrue())
	})

	It("truncates a replicated file's WAL through Litestream, and restores the sealed stream from the replica", func() {
		replicaDir := filepath.Join(GinkgoT().TempDir(), "replica")
		replica := &sqlite.Replica{Lease: replicaLease(GinkgoT().TempDir(), "host-a"), Client: func(name string) (litestream.ReplicaClient, error) {
			return file.NewReplicaClient(filepath.Join(replicaDir, name)), nil
		}}
		open := func() *sqlite.Backend {
			backend, err := sqlite.Open(sqlite.Options{Path: path, Schema: recordstoretest.Schema, TTL: time.Hour, SweepInterval: time.Hour, Replica: replica})
			Expect(err).ToNot(HaveOccurred())
			return backend
		}
		backend := open()
		_, err := backend.Append(ctx, "run-1", recordstoretest.Kind, recordstoretest.SampleRows(1, 500))
		Expect(err).ToNot(HaveOccurred())
		before := walBytes(backend.Path())

		Expect(backend.Seal(ctx, "run-1")).To(Succeed())
		Expect(walBytes(backend.Path())).To(BeNumerically("<", before))
		file := backend.Path()
		Expect(backend.Close()).To(Succeed())

		for _, suffix := range []string{"", "-wal", "-shm"} {
			Expect(os.RemoveAll(file + suffix)).To(Succeed())
		}
		restored := open()
		DeferCleanup(restored.Close)
		meta, err := restored.Meta(ctx, "run-1")
		Expect(err).ToNot(HaveOccurred())
		Expect(meta.Sealed).To(BeTrue())
		seqs, _ := recordstoretest.Scanned(restored, "run-1", 0)
		Expect(seqs).To(HaveLen(500))
	})
})
