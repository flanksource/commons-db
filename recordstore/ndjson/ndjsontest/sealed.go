// Package ndjsontest holds the specs every sealed format of the ndjson
// backend passes, for the packages registering one to run against theirs.
package ndjsontest

import (
	"context"
	"sync"
	"time"

	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"

	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/ndjson"
	"github.com/flanksource/commons-db/recordstore/recordstoretest"
)

// Clock is a settable clock, read by the backend's goroutines while a spec
// advances it.
type Clock struct {
	mu  sync.Mutex
	now time.Time
}

func NewClock() *Clock { return &Clock{now: time.Now()} }

func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// SealedSpecs registers the conformance suite against a backend keeping
// sealed streams in format, which must be registered, plus the specs of the
// file a seal writes and a reopen removes. suffix is the format's file suffix.
func SealedSpecs(format, suffix string) {
	ginkgo.Describe("ndjson backend sealing streams as "+format, func() {
		recordstoretest.Conformance(func() recordstoretest.Harness {
			clock := NewClock()
			dir := ginkgo.GinkgoT().TempDir()
			open := func() recordstore.Backend {
				backend, err := ndjson.New(ndjson.Options{
					Dir: dir, Schema: recordstoretest.Schema, MaxBytes: 1 << 20, KeepStreams: 100, TTL: recordstoretest.TTL, Now: clock.Now,
					Sealed: format,
				})
				gomega.Expect(err).ToNot(gomega.HaveOccurred())
				return backend
			}
			return recordstoretest.Harness{
				Backend: open(), Elapse: clock.Advance, Advance: clock.Advance, Now: clock.Now, Reopen: open,
			}
		})

		open := func() *ndjson.Backend {
			backend, err := ndjson.New(ndjson.Options{
				Dir: ginkgo.GinkgoT().TempDir(), Schema: recordstoretest.Schema, MaxBytes: 1 << 20, KeepStreams: 10, Sealed: format,
			})
			gomega.Expect(err).ToNot(gomega.HaveOccurred())
			return backend
		}

		ginkgo.It("keeps a sealed stream in a "+suffix+" file, and a reopened one in a plain file again", func() {
			ctx := context.Background()
			backend := open()
			_, err := backend.Append(ctx, "run-1", recordstoretest.Kind, recordstoretest.SampleRows(1, 3))
			gomega.Expect(err).ToNot(gomega.HaveOccurred())
			plain, err := backend.File(ctx, "run-1")
			gomega.Expect(err).ToNot(gomega.HaveOccurred())
			_, written := recordstoretest.Scanned(backend, "run-1", 0)

			gomega.Expect(backend.Seal(ctx, "run-1")).To(gomega.Succeed())
			sealed, err := backend.File(ctx, "run-1")
			gomega.Expect(err).ToNot(gomega.HaveOccurred())
			gomega.Expect(sealed).To(gomega.Equal(plain + suffix))
			gomega.Expect(plain).ToNot(gomega.BeAnExistingFile())
			seqs, rows := recordstoretest.Scanned(backend, "run-1", 1)
			gomega.Expect(seqs).To(gomega.Equal([]int64{2, 3}))
			gomega.Expect(rows).To(gomega.Equal(written[1:]))

			meta, err := backend.Meta(ctx, "run-1")
			gomega.Expect(err).ToNot(gomega.HaveOccurred())
			gomega.Expect(backend.Reopen(ctx, "run-1", meta.Generation)).To(gomega.Succeed())
			reopened, err := backend.File(ctx, "run-1")
			gomega.Expect(err).ToNot(gomega.HaveOccurred())
			gomega.Expect(reopened).To(gomega.Equal(plain))
			gomega.Expect(sealed).ToNot(gomega.BeAnExistingFile())
			_, err = backend.Append(ctx, "run-1", recordstoretest.Kind, recordstoretest.SampleRows(4, 4))
			gomega.Expect(err).ToNot(gomega.HaveOccurred())
			seqs, _ = recordstoretest.Scanned(backend, "run-1", 0)
			gomega.Expect(seqs).To(gomega.Equal([]int64{1, 2, 3, 4}))
		})

		ginkgo.It("scans a stream while a seal rewrites its file and a reopen writes it plain", func() {
			ctx := context.Background()
			backend := open()
			_, err := backend.Append(ctx, "run-1", recordstoretest.Kind, recordstoretest.SampleRows(1, 3))
			gomega.Expect(err).ToNot(gomega.HaveOccurred())

			stop := make(chan struct{})
			scanned := make(chan error, 1)
			go func() {
				defer ginkgo.GinkgoRecover()
				for {
					select {
					case <-stop:
						scanned <- nil
						return
					default:
					}
					if err := backend.Scan(ctx, "run-1", 0, func(int64, recordstore.Row) error { return nil }); err != nil {
						scanned <- err
						return
					}
				}
			}()
			for range 50 {
				gomega.Expect(backend.Seal(ctx, "run-1")).To(gomega.Succeed())
				meta, err := backend.Meta(ctx, "run-1")
				gomega.Expect(err).ToNot(gomega.HaveOccurred())
				gomega.Expect(backend.Reopen(ctx, "run-1", meta.Generation)).To(gomega.Succeed())
			}
			close(stop)
			gomega.Expect(<-scanned).To(gomega.Succeed())
		})
	})
}
