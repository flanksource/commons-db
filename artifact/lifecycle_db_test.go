package artifact_test

import (
	"bytes"
	"context"
	"io"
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

var (
	lifecycleTenantA = uuid.MustParse("0198b000-0000-7000-8000-00000000000a")
	lifecycleTenantB = uuid.MustParse("0198b000-0000-7000-8000-00000000000b")
	lifecycleBody    = []byte(strings.Repeat("lifecycle-bytes!", 4))
)

func saveBody(h *harness, ctx context.Context, req artifact.SaveRequest) *artifact.Artifact {
	GinkgoHelper()
	req.Body = bytes.NewReader(lifecycleBody)
	a, err := h.store.Save(ctx, req)
	Expect(err).NotTo(HaveOccurred())
	return a
}

var _ = Describe("Store.Expire", Ordered, Label("db"), func() {
	var (
		h                                          *harness
		orphan, idle, claimed, recentlyRead, owned *artifact.Artifact
		policies                                   = map[string]artifact.Policy{"github-artifact": {IdleWindow: 24 * time.Hour}}
	)

	BeforeAll(func() {
		h = newHarness("artifact_expire", nil)
		ctxA := withTenant(context.Background(), lifecycleTenantA)
		ctxB := withTenant(context.Background(), lifecycleTenantB)
		orphanExpiry := h.clock.Now().Add(time.Hour)
		upstream := &artifact.Upstream{Kind: "unregistered", URL: "https://example.invalid/a.zip"}

		orphan = saveBody(h, ctxA, artifact.SaveRequest{Kind: "upload", Ref: "orphan", ExpiresAt: &orphanExpiry})
		claimed = saveBody(h, ctxA, artifact.SaveRequest{Kind: "upload", Ref: "claimed"})
		idle = saveBody(h, ctxB, artifact.SaveRequest{Kind: "github-artifact", Ref: "idle", Upstream: upstream})
		recentlyRead = saveBody(h, ctxB, artifact.SaveRequest{Kind: "github-artifact", Ref: "recent", Upstream: upstream})
		// Claimed: an owner holds it, so its kind's idle window does not apply.
		owned = saveBody(h, ctxB, artifact.SaveRequest{Kind: "github-artifact", Ref: "owned"})
		Expect(h.store.Claim(ctxB, "github-artifact", []string{"owned"}, "report", "r-1")).To(Succeed())

		h.clock.Advance(48 * time.Hour)
		Expect(readAll(h.store.Open(ctxB, recentlyRead.ID))).To(Equal(lifecycleBody))
	})

	want := func() artifact.ExpireReport {
		return artifact.ExpireReport{Tombstoned: 1, Deleted: 1, Bytes: int64(2 * len(lifecycleBody))}
	}

	It("DryRun reports the candidates across tenants without changing anything", func() {
		report, err := h.store.Expire(context.Background(), artifact.ExpireOptions{Policies: policies, Batch: 1, DryRun: true})
		Expect(err).NotTo(HaveOccurred())
		Expect(report).To(Equal(want()))
		for _, a := range []*artifact.Artifact{orphan, idle} {
			Expect(filepath.Join(h.dir, a.Path)).To(BeAnExistingFile())
		}
	})

	It("tombstones idle rows with an upstream and deletes expired rows without one, and their blobs", func() {
		report, err := h.store.Expire(context.Background(), artifact.ExpireOptions{Policies: policies, Batch: 1})
		Expect(err).NotTo(HaveOccurred())
		Expect(report).To(Equal(want()))

		_, err = h.row(orphan.ID)
		Expect(err).To(MatchError(artifact.ErrNotFound))
		tomb, err := h.row(idle.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect([]any{tomb.Path, tomb.Content, tomb.BlobDeletedAt.Equal(h.clock.Now())}).To(Equal([]any{(*string)(nil), []byte(nil), true}))
		for _, a := range []*artifact.Artifact{orphan, idle} {
			Expect(filepath.Join(h.dir, a.Path)).NotTo(BeAnExistingFile())
		}
		for _, a := range []*artifact.Artifact{claimed, recentlyRead, owned} {
			Expect(filepath.Join(h.dir, a.Path)).To(BeAnExistingFile())
		}
		kept, err := h.row(owned.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(kept.BlobDeletedAt).To(BeNil(), "a claimed artifact idle past its kind's window is kept")
	})

	It("answers ErrGone for a tombstone whose upstream kind has no rehydrator, and a rerun is a no-op", func() {
		_, _, err := h.store.Open(withTenant(context.Background(), lifecycleTenantB), idle.ID)
		Expect(err).To(MatchError(artifact.ErrGone))

		report, err := h.store.Expire(context.Background(), artifact.ExpireOptions{Policies: policies, Batch: 10})
		Expect(err).NotTo(HaveOccurred())
		Expect(report).To(Equal(artifact.ExpireReport{}))
	})

	It("limits both TTL and idle candidates to the selected kind", func() {
		const selected, unrelated = "cache-scope", "unrelated-scope"
		ctx := withTenant(context.Background(), lifecycleTenantA)
		pastExpiry := h.clock.Now().Add(-time.Minute)
		var removed, kept []*artifact.Artifact
		for _, kind := range []string{selected, unrelated} {
			rows := []*artifact.Artifact{
				saveBody(h, ctx, artifact.SaveRequest{Kind: kind, Ref: "ttl", ExpiresAt: &pastExpiry}),
				saveBody(h, ctx, artifact.SaveRequest{Kind: kind, Ref: "idle"}),
			}
			if kind == selected {
				removed = rows
			} else {
				kept = rows
			}
		}
		h.clock.Advance(time.Hour)
		opts := artifact.ExpireOptions{Kind: selected, Policies: map[string]artifact.Policy{
			selected: {IdleWindow: time.Minute}, unrelated: {IdleWindow: time.Minute},
		}, DryRun: true}
		report, err := h.store.Expire(ctx, opts)
		Expect(err).NotTo(HaveOccurred())
		Expect(report).To(Equal(artifact.ExpireReport{Deleted: 2, Bytes: int64(2 * len(lifecycleBody))}))
		opts.DryRun = false
		applied, err := h.store.Expire(ctx, opts)
		Expect(err).NotTo(HaveOccurred())
		Expect(applied).To(Equal(report))
		for _, a := range removed {
			_, err := h.row(a.ID)
			Expect(err).To(MatchError(artifact.ErrNotFound))
			Expect(filepath.Join(h.dir, a.Path)).NotTo(BeAnExistingFile())
		}
		for _, a := range kept {
			Expect(readAll(h.store.Open(ctx, a.ID))).To(Equal(lifecycleBody))
		}
	})
})

type fakeRehydrator struct {
	mu      sync.Mutex
	scopes  []any
	release chan struct{}
	body    []byte
}

func (f *fakeRehydrator) Fetch(ctx context.Context, _ artifact.Artifact) (artifact.Content, error) {
	f.mu.Lock()
	f.scopes = append(f.scopes, ctx.Value(rehydrateScopeKey{}))
	release := f.release
	f.mu.Unlock()
	if release != nil {
		<-release
	}
	return artifact.Content{Body: io.NopCloser(bytes.NewReader(f.body)), ETag: "etag-2"}, nil
}

func (f *fakeRehydrator) reset(release chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.scopes, f.release = nil, release
}

func (f *fakeRehydrator) seen() []any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]any(nil), f.scopes...)
}

var _ = Describe("Store rehydration", Ordered, Label("db"), func() {
	var (
		h       *harness
		fake    = &fakeRehydrator{body: []byte(strings.Repeat("refetched-bytes!", 3))}
		ctxA    context.Context
		tracked *artifact.Artifact
	)

	BeforeAll(func() {
		h = newHarness("artifact_rehydrate", func(o *artifact.Options) {
			o.Rehydrators = map[string]artifact.Rehydrator{"github": fake}
		})
		ctxA = withTenant(context.Background(), lifecycleTenantA)
		tracked = saveBody(h, ctxA, artifact.SaveRequest{
			Kind: "github-artifact", Ref: "run-1",
			Upstream: &artifact.Upstream{Kind: "github", URL: "https://example.invalid/run-1", ETag: "etag-1"},
		})
	})

	It("refetches an expired tombstone under the artifact's tenant and clears the tombstone", func() {
		fake.reset(nil)
		h.clock.Advance(2 * time.Hour)
		_, err := h.store.Expire(context.Background(), artifact.ExpireOptions{
			Policies: map[string]artifact.Policy{"github-artifact": {IdleWindow: time.Hour}}, Batch: 10,
		})
		Expect(err).NotTo(HaveOccurred())

		a, rc, err := h.store.Open(ctxA, tracked.ID)
		Expect(readAll(a, rc, err)).To(Equal(fake.body))
		Expect(fake.seen()).To(Equal([]any{lifecycleTenantA}))
		Expect([]any{a.UpstreamETag, a.Checksum, a.Size}).To(Equal([]any{"etag-2", sha(fake.body), int64(len(fake.body))}))

		stored, err := h.row(tracked.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect([]any{stored.BlobDeletedAt, stored.Path != nil}).To(Equal([]any{(*time.Time)(nil), true}))
	})

	// removeBlob deletes the tracked artifact's blob from the backend, so the next Open
	// rehydrates it.
	removeBlob := func() {
		GinkgoHelper()
		current, err := h.store.List(ctxA, artifact.Filter{Kind: "github-artifact"})
		Expect(err).NotTo(HaveOccurred())
		Expect(current).To(HaveLen(1))
		Expect(os.Remove(filepath.Join(h.dir, current[0].Path))).To(Succeed())
	}
	// openDuringFetch starts an Open that blocks inside the rehydrator, runs during once the
	// fetch is in flight, lets the fetch finish and returns what Open answered.
	openDuringFetch := func(during func()) ([]byte, error) {
		GinkgoHelper()
		release := make(chan struct{})
		fake.reset(release)
		type opened struct {
			body []byte
			err  error
		}
		done := make(chan opened, 1)
		go func() {
			_, rc, err := h.store.Open(ctxA, tracked.ID)
			if err != nil {
				done <- opened{err: err}
				return
			}
			defer rc.Close() //nolint:errcheck
			body, err := io.ReadAll(rc)
			done <- opened{body: body, err: err}
		}()
		Eventually(fake.seen).Should(HaveLen(1), "the fetch is in flight")
		during()
		close(release)
		result := <-done
		return result.body, result.err
	}
	trackedBlobs := func() []string {
		GinkgoHelper()
		blobs, err := filepath.Glob(filepath.Join(h.dir, "artifacts", lifecycleTenantA.String(), "github-artifact", "*", "*", "*"))
		Expect(err).NotTo(HaveOccurred())
		return blobs
	}

	It("fetches once for concurrent opens of a blob missing from the backend, late openers included", func() {
		removeBlob()
		release := make(chan struct{})
		fake.reset(release)
		const openers = 6
		bodies := make([][]byte, openers)
		var wg sync.WaitGroup
		for i := range openers {
			wg.Go(func() {
				defer GinkgoRecover()
				bodies[i] = readAll(h.store.Open(ctxA, tracked.ID))
			})
		}
		// Whether an opener joins the in-flight fetch or arrives after it finished, it is
		// served the refetched content without another fetch.
		Eventually(fake.seen).Should(HaveLen(1))
		close(release)
		wg.Wait()

		Expect(fake.seen()).To(HaveLen(1))
		Expect(bodies).To(HaveEach(Equal(fake.body)))
	})

	It("keeps a save made while the content was refetched, and removes the refetched blob", func() {
		removeBlob()
		newer := []byte(strings.Repeat("saved-meanwhile!", 3))
		_, err := openDuringFetch(func() {
			_, err := h.store.Save(ctxA, artifact.SaveRequest{Kind: "github-artifact", Ref: "run-1", Body: bytes.NewReader(newer),
				Upstream: &artifact.Upstream{Kind: "github", URL: "https://example.invalid/run-1"}})
			Expect(err).NotTo(HaveOccurred())
		})
		Expect(err).To(MatchError(artifact.ErrChanged))

		Expect(readAll(h.store.Open(ctxA, tracked.ID))).To(Equal(newer))
		current, err := h.store.List(ctxA, artifact.Filter{Kind: "github-artifact"})
		Expect(err).NotTo(HaveOccurred())
		Expect(trackedBlobs()).To(Equal([]string{filepath.Join(h.dir, current[0].Path)}))
	})

	It("answers ErrNotFound for an artifact deleted while its content was refetched, leaving no blob", func() {
		removeBlob()
		_, err := openDuringFetch(func() {
			Expect(h.store.Delete(ctxA, tracked.ID)).To(Succeed())
		})
		Expect(err).To(MatchError(artifact.ErrNotFound))
		Expect(trackedBlobs()).To(BeEmpty())
	})
})
