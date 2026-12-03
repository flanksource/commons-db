package artifact_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/flanksource/commons-db/artifact"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Store blob ownership", Ordered, Label("db"), func() {
	var (
		h       *harness
		backend *hookedBackend
		fake    = &fakeRehydrator{body: []byte(strings.Repeat("refetched-bytes!", 3))}
		ctx     = withTenant(context.Background(), uuid.MustParse("0198b000-0000-7000-8000-0000000000c1"))
		github  = &artifact.Upstream{Kind: "github", URL: "https://example.invalid/run.log"}
	)

	BeforeAll(func() {
		h = newHarness("artifact_blob_ownership", func(o *artifact.Options) {
			backend = &hookedBackend{Backend: o.Backend}
			o.Backend = backend
			o.Rehydrators = map[string]artifact.Rehydrator{"github": fake}
		})
	})
	AfterEach(func() { backend.setOnDelete(nil) })

	writeObject := func(key string, body []byte) {
		GinkgoHelper()
		Expect(os.MkdirAll(filepath.Dir(filepath.Join(h.dir, key)), 0o755)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(h.dir, key), body, 0o600)).To(Succeed())
	}
	// advisoryWaiters counts sessions of the spec's database waiting for an advisory lock.
	advisoryWaiters := func() int {
		var n int
		Expect(h.db.Raw(`SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND NOT granted
			AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`).Scan(&n).Error).To(Succeed())
		return n
	}

	It("expires a whole batch when one blob cannot be deleted, keeping no row whose blob is gone", func() {
		expires := h.clock.Now().Add(time.Hour)
		first := saveBody(h, ctx, artifact.SaveRequest{Kind: "upload", Ref: "first", ExpiresAt: &expires})
		second := saveBody(h, ctx, artifact.SaveRequest{Kind: "upload", Ref: "second", ExpiresAt: &expires})
		backend.setOnDelete(func(key string) error {
			if key == second.Path {
				return errors.New("backend refused the delete")
			}
			return nil
		})
		h.clock.Advance(2 * time.Hour)

		_, err := h.store.Expire(context.Background(), artifact.ExpireOptions{Batch: 10})
		Expect(err).To(MatchError(ContainSubstring(second.Path)))
		for _, a := range []*artifact.Artifact{first, second} {
			_, err := h.row(a.ID)
			Expect(err).To(MatchError(artifact.ErrNotFound), "row %s", a.Ref)
		}
		Expect(filepath.Join(h.dir, first.Path)).NotTo(BeAnExistingFile())
		Expect(filepath.Join(h.dir, second.Path)).To(BeAnExistingFile(), "the blob that could not be deleted is reported, not referenced")
	})

	It("does not let an adoption register a replaced blob while it is being deleted", func() {
		const shared = "legacy/shared.log"
		writeObject(shared, []byte("adopted object"))
		_, err := h.store.Save(ctx, artifact.SaveRequest{Kind: "log", Ref: "r1", AdoptPath: shared})
		Expect(err).NotTo(HaveOccurred())

		held, release := make(chan struct{}), make(chan struct{})
		backend.setOnDelete(func(key string) error {
			if key == shared {
				close(held)
				<-release
			}
			return nil
		})
		replaced := make(chan error, 1)
		go func() {
			_, err := h.store.Save(ctx, artifact.SaveRequest{Kind: "log", Ref: "r1", Body: bytes.NewReader([]byte("replacement"))})
			replaced <- err
		}()
		Eventually(held).Should(BeClosed(), "the replaced blob is being deleted")

		adopted := make(chan error, 1)
		go func() {
			_, err := h.store.Save(ctx, artifact.SaveRequest{Kind: "log", Ref: "r2", AdoptPath: shared})
			adopted <- err
		}()
		Eventually(func() bool { return len(adopted) > 0 || advisoryWaiters() > 0 }).Should(BeTrue(),
			"the adoption finished or waits for the deletion")
		close(release)

		Eventually(replaced).Should(Receive(BeNil()))
		var adoptErr error
		Eventually(adopted).Should(Receive(&adoptErr))
		Expect(adoptErr).To(MatchError(artifact.ErrBlobNotFound))
		_, _, err = h.store.OpenRef(ctx, "log", "r2")
		Expect(err).To(MatchError(artifact.ErrNotFound))
	})

	It("keeps an adoption that changed the compression while the content was refetched", func() {
		const key = "legacy/run.log"
		writeObject(key, []byte("first adoption, plain"))
		a, err := h.store.Save(ctx, artifact.SaveRequest{Kind: "log", Ref: "run", AdoptPath: key, Upstream: github})
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Remove(filepath.Join(h.dir, key))).To(Succeed())

		release := make(chan struct{})
		fake.reset(release)
		opened := make(chan error, 1)
		go func() {
			_, rc, err := h.store.Open(ctx, a.ID)
			if err == nil {
				_ = rc.Close()
			}
			opened <- err
		}()
		Eventually(fake.seen).Should(HaveLen(1), "the fetch is in flight")
		newer := []byte("adopted again, gzipped")
		writeObject(key, gzipped(newer))
		_, err = h.store.Save(ctx, artifact.SaveRequest{Kind: "log", Ref: "run", AdoptPath: key, Compress: true, Upstream: github})
		Expect(err).NotTo(HaveOccurred())
		close(release)

		Eventually(opened).Should(Receive(MatchError(artifact.ErrChanged)))
		_, rc, err := h.store.Open(ctx, a.ID)
		Expect(err).NotTo(HaveOccurred())
		defer rc.Close() //nolint:errcheck
		Expect(io.ReadAll(rc)).To(Equal(newer))
	})
})
