package artifact_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/flanksource/commons-db/artifact"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Store save and open", Ordered, Label("db"), func() {
	var (
		h            *harness
		tenantA      = uuid.MustParse("0198a000-0000-7000-8000-00000000000a")
		tenantB      = uuid.MustParse("0198a000-0000-7000-8000-00000000000b")
		ctxA, ctxB   context.Context
		small, large []byte
	)

	BeforeAll(func() {
		h = newHarness("artifact_store", nil)
		ctxA = withTenant(context.Background(), tenantA)
		ctxB = withTenant(context.Background(), tenantB)
		small = []byte("tiny note")                                 // 9 bytes, below InlineMax 16
		large = []byte(strings.Repeat("0123456789abcdef", 4) + "!") // 65 bytes, above it
	})

	backendFile := func(key string) string { return filepath.Join(h.dir, key) }

	It("stores content at or below InlineMax inline with its size, sha256 and sniffed type", func() {
		a, err := h.store.Save(ctxA, artifact.SaveRequest{Kind: "note", Ref: "inline", Body: bytes.NewReader(small)})
		Expect(err).NotTo(HaveOccurred())
		Expect([]any{a.TenantID, a.Path, a.Size, a.Checksum, a.ContentType}).To(Equal(
			[]any{tenantA, "", int64(len(small)), sha(small), "text/plain; charset=utf-8"}))

		stored, err := h.row(a.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(stored.Content).To(Equal(small))
		Expect(readAll(h.store.Open(ctxA, a.ID))).To(Equal(small))
	})

	It("streams content above InlineMax to the backend under artifacts/<tenant>/<kind>/<yyyy>/<mm>/<id>", func() {
		a, err := h.store.Save(ctxA, artifact.SaveRequest{
			Kind: "log", Ref: "backend", ContentType: "text/x-log", Body: bytes.NewReader(large),
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(a.Path).To(Equal(fmt.Sprintf("artifacts/%s/log/2026/03/%s", tenantA, a.ID)))
		Expect([]any{a.Size, a.Checksum, a.ContentType}).To(Equal([]any{int64(len(large)), sha(large), "text/x-log"}))
		Expect(os.ReadFile(backendFile(a.Path))).To(Equal(large))
		Expect(readAll(h.store.OpenRef(ctxA, "log", "backend"))).To(Equal(large))
	})

	DescribeTable("gzips stored bytes when Compress is set and Open returns the original bytes",
		func(ref string, body func() []byte) {
			a, err := h.store.Save(ctxA, artifact.SaveRequest{Kind: "zip", Ref: ref, Compress: true, Body: bytes.NewReader(body())})
			Expect(err).NotTo(HaveOccurred())
			Expect(a.Checksum).To(Equal(sha(body())))

			stored, err := h.row(a.ID)
			Expect(err).NotTo(HaveOccurred())
			Expect(*stored.Compression).To(Equal("gzip"))
			Expect(readAll(h.store.Open(ctxA, a.ID))).To(Equal(body()))
		},
		Entry("inline", "inline", func() []byte { return small }),
		Entry("backend", "backend", func() []byte { return large }),
	)

	It("rejects a body over MaxSize without leaving a row or a blob", func() {
		_, err := h.store.Save(ctxA, artifact.SaveRequest{
			Kind: "capped", Ref: "too-big", MaxSize: 32, Body: bytes.NewReader(large),
		})
		Expect(err).To(MatchError(artifact.ErrTooLarge))

		_, _, err = h.store.OpenRef(ctxA, "capped", "too-big")
		Expect(err).To(MatchError(artifact.ErrNotFound))
		Expect(filepath.Glob(filepath.Join(h.dir, "artifacts", tenantA.String(), "capped", "*", "*", "*"))).To(BeEmpty())
	})

	It("upserts on (kind, ref): keeps the id, serves the new content and deletes the replaced blob", func() {
		first, err := h.store.Save(ctxA, artifact.SaveRequest{Kind: "upsert", Ref: "r", Body: bytes.NewReader(large)})
		Expect(err).NotTo(HaveOccurred())
		replacement := []byte(strings.Repeat("z", 40))

		second, err := h.store.Save(ctxA, artifact.SaveRequest{Kind: "upsert", Ref: "r", Body: bytes.NewReader(replacement)})
		Expect(err).NotTo(HaveOccurred())
		Expect(second.ID).To(Equal(first.ID))
		Expect(second.Path).NotTo(Equal(first.Path))
		Expect(backendFile(first.Path)).NotTo(BeAnExistingFile())
		Expect(readAll(h.store.Open(ctxA, first.ID))).To(Equal(replacement))
	})

	It("adopts an object already in the backend in place, checksumming its uncompressed bytes", func() {
		const key = "legacy/job.log.gz"
		Expect(os.MkdirAll(filepath.Dir(backendFile(key)), 0o755)).To(Succeed())
		Expect(os.WriteFile(backendFile(key), gzipped(large), 0o600)).To(Succeed())

		a, err := h.store.Save(ctxA, artifact.SaveRequest{Kind: "adopted", Ref: "job-1", Compress: true, AdoptPath: key})
		Expect(err).NotTo(HaveOccurred())
		Expect([]any{a.Path, a.Size, a.Checksum}).To(Equal([]any{key, int64(len(large)), sha(large)}))
		Expect(readAll(h.store.Open(ctxA, a.ID))).To(Equal(large))
	})

	It("refuses to adopt a path another artifact owns, and adopts it again for its own ref", func() {
		const key = "legacy/shared.log.gz"
		Expect(os.MkdirAll(filepath.Dir(backendFile(key)), 0o755)).To(Succeed())
		Expect(os.WriteFile(backendFile(key), gzipped(large), 0o600)).To(Succeed())
		adopt := func(ref string) error {
			_, err := h.store.Save(ctxA, artifact.SaveRequest{Kind: "adopted", Ref: ref, Compress: true, AdoptPath: key})
			return err
		}

		Expect(adopt("owner")).To(Succeed())
		Expect(adopt("owner")).To(Succeed(), "adopting again for the same ref keeps the one owner")
		Expect(adopt("second")).To(MatchError(artifact.ErrPathInUse))
		_, _, err := h.store.OpenRef(ctxA, "adopted", "second")
		Expect(err).To(MatchError(artifact.ErrNotFound))
		Expect(backendFile(key)).To(BeAnExistingFile(), "the owner's blob survives the refused adoption")
	})

	DescribeTable("refuses an AdoptPath that could alias another key or a blob the store wrote",
		func(adoptPath string) {
			_, err := h.store.Save(ctxA, artifact.SaveRequest{Kind: "adopted", Ref: "alias", AdoptPath: adoptPath})
			Expect(err).To(MatchError(ContainSubstring("AdoptPath")))
			_, _, err = h.store.OpenRef(ctxA, "adopted", "alias")
			Expect(err).To(MatchError(artifact.ErrNotFound))
		},
		Entry("doubled separator", "legacy//shared.log.gz"),
		Entry("dot segment", "legacy/./shared.log.gz"),
		Entry("parent segment", "other/../legacy/shared.log.gz"),
		Entry("leading slash", "/legacy/shared.log.gz"),
		Entry("trailing slash", "legacy/"),
		Entry("the store's own key space", "artifacts/"+tenantA.String()+"/log/2026/03/x"),
	)

	It("serializes concurrent first saves of one ref, leaving no blob without a row", func() {
		const savers = 8
		var wg sync.WaitGroup
		for range savers {
			wg.Go(func() {
				defer GinkgoRecover()
				_, err := h.store.Save(ctxA, artifact.SaveRequest{Kind: "race", Ref: "first", Body: bytes.NewReader(large)})
				Expect(err).NotTo(HaveOccurred())
			})
		}
		wg.Wait()

		saved, err := h.store.List(ctxA, artifact.Filter{Kind: "race"})
		Expect(err).NotTo(HaveOccurred())
		Expect(saved).To(HaveLen(1))
		blobs, err := filepath.Glob(filepath.Join(h.dir, "artifacts", tenantA.String(), "race", "*", "*", "*"))
		Expect(err).NotTo(HaveOccurred())
		Expect(blobs).To(Equal([]string{backendFile(saved[0].Path)}))
	})

	It("answers ErrNotFound for another tenant's artifact on every tenant-scoped call", func() {
		a, err := h.store.Save(ctxA, artifact.SaveRequest{Kind: "private", Ref: "mine", Body: bytes.NewReader(small)})
		Expect(err).NotTo(HaveOccurred())

		_, _, err = h.store.Open(ctxB, a.ID)
		Expect(err).To(MatchError(artifact.ErrNotFound))
		_, _, err = h.store.OpenRef(ctxB, "private", "mine")
		Expect(err).To(MatchError(artifact.ErrNotFound))
		Expect(h.store.Delete(ctxB, a.ID)).To(MatchError(artifact.ErrNotFound))
		Expect(h.store.List(ctxB, artifact.Filter{Kind: "private"})).To(BeEmpty())
		Expect(readAll(h.store.Open(ctxA, a.ID))).To(Equal(small))
	})

	It("propagates the tenant resolver's error", func() {
		_, err := h.store.Save(context.Background(), artifact.SaveRequest{Kind: "note", Ref: "x", Body: bytes.NewReader(small)})
		Expect(err).To(MatchError(errNoTenant))
		_, _, err = h.store.Open(context.Background(), uuid.New())
		Expect(err).To(MatchError(errNoTenant))
	})

	It("Delete removes the row and its blob", func() {
		a, err := h.store.Save(ctxA, artifact.SaveRequest{Kind: "doomed", Ref: "d", Body: bytes.NewReader(large)})
		Expect(err).NotTo(HaveOccurred())

		Expect(h.store.Delete(ctxA, a.ID)).To(Succeed())
		Expect(backendFile(a.Path)).NotTo(BeAnExistingFile())
		_, err = h.row(a.ID)
		Expect(err).To(MatchError(artifact.ErrNotFound))
	})

	It("Claim clears expiry and sets the owner; Release sets expiry; unknown refs fail with ErrNotFound", func() {
		expires := h.clock.Now().Add(24 * time.Hour)
		a, err := h.store.Save(ctxA, artifact.SaveRequest{Kind: "upload", Ref: "u1", ExpiresAt: &expires, Body: bytes.NewReader(small)})
		Expect(err).NotTo(HaveOccurred())

		Expect(h.store.Claim(ctxA, "upload", []string{"u1"}, "todo", "t-1")).To(Succeed())
		claimed, err := h.row(a.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect([]any{claimed.ExpiresAt, *claimed.OwnerKind, *claimed.OwnerID}).To(Equal([]any{(*time.Time)(nil), "todo", "t-1"}))

		releaseAt := h.clock.Now().Add(time.Hour)
		Expect(h.store.Release(ctxA, "upload", []string{"u1"}, releaseAt)).To(Succeed())
		released, err := h.row(a.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(released.ExpiresAt.Equal(releaseAt)).To(BeTrue(), "expires_at %v, want %v", released.ExpiresAt, releaseAt)

		// Idle expiry skips rows with an owner_kind, so a claim must set one.
		Expect(h.store.Claim(ctxA, "upload", []string{"u1"}, "", "t-2")).To(MatchError(ContainSubstring("ownerKind")))
		Expect(h.store.Claim(ctxA, "upload", []string{"u1", "missing"}, "todo", "t-2")).To(MatchError(artifact.ErrNotFound))
		Expect(h.store.Claim(ctxB, "upload", []string{"u1"}, "todo", "t-2")).To(MatchError(artifact.ErrNotFound))
		unchanged, err := h.row(a.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(*unchanged.OwnerID).To(Equal("t-1"))
	})

	It("lists by owner and reports per-kind stats for the context tenant only", func() {
		tenantC := uuid.MustParse("0198a000-0000-7000-8000-00000000000c")
		ctxC := withTenant(context.Background(), tenantC)
		expires := h.clock.Now().Add(time.Hour)
		for owner, expiresAt := range map[string]*time.Time{"todo-1": &expires, "todo-2": nil} {
			_, err := h.store.Save(ctxC, artifact.SaveRequest{
				Kind: "attachment", Ref: owner, OwnerKind: "todo", OwnerID: owner,
				ExpiresAt: expiresAt, Body: bytes.NewReader(small),
			})
			Expect(err).NotTo(HaveOccurred())
		}

		listed, err := h.store.List(ctxC, artifact.Filter{Kind: "attachment", OwnerKind: "todo", OwnerID: "todo-2"})
		Expect(err).NotTo(HaveOccurred())
		Expect(listed).To(HaveLen(1))
		Expect(listed[0].Ref).To(Equal("todo-2"))

		Expect(h.store.Stats(ctxC)).To(Equal([]artifact.KindStats{
			{Kind: "attachment", Count: 2, Bytes: int64(2 * len(small)), Tombstoned: 0, Expiring: 1},
		}))
	})
})
