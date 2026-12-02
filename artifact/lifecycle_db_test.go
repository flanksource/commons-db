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
		h                                   *harness
		orphan, idle, claimed, recentlyRead *artifact.Artifact
		policies                            = map[string]artifact.Policy{
			"github-artifact": {IdleWindow: 24 * time.Hour},
			"upload":          {IdleWindow: 24 * time.Hour},
		}
	)

	BeforeAll(func() {
		h = newHarness("artifact_expire", nil)
		ctxA := withTenant(context.Background(), lifecycleTenantA)
		ctxB := withTenant(context.Background(), lifecycleTenantB)
		orphanExpiry := h.clock.Now().Add(time.Hour)
		upstream := &artifact.Upstream{Kind: "unregistered", URL: "https://example.invalid/a.zip"}

		orphan = saveBody(h, ctxA, artifact.SaveRequest{Kind: "upload", Ref: "orphan", ExpiresAt: &orphanExpiry})
		claimed = saveBody(h, ctxA, artifact.SaveRequest{Kind: "upload", Ref: "claimed"})
		Expect(h.store.Claim(ctxA, "upload", []string{"claimed"}, "job", "run-1")).To(Succeed())
		idle = saveBody(h, ctxB, artifact.SaveRequest{Kind: "github-artifact", Ref: "idle", Upstream: upstream})
		recentlyRead = saveBody(h, ctxB, artifact.SaveRequest{Kind: "github-artifact", Ref: "recent", Upstream: upstream})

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

	It("tombstones idle rows with an upstream and deletes expired rows without one, blobs first", func() {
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
		for _, a := range []*artifact.Artifact{claimed, recentlyRead} {
			Expect(filepath.Join(h.dir, a.Path)).To(BeAnExistingFile())
		}
	})

	It("answers ErrGone for a tombstone whose upstream kind has no rehydrator, and a rerun is a no-op", func() {
		_, _, err := h.store.Open(withTenant(context.Background(), lifecycleTenantB), idle.ID)
		Expect(err).To(MatchError(artifact.ErrGone))

		report, err := h.store.Expire(context.Background(), artifact.ExpireOptions{Policies: policies, Batch: 10})
		Expect(err).NotTo(HaveOccurred())
		Expect(report).To(Equal(artifact.ExpireReport{}))
	})

	It("preserves short-window reads and expires them once they are actually idle", func() {
		ctx := withTenant(context.Background(), lifecycleTenantA)
		a := saveBody(h, ctx, artifact.SaveRequest{Kind: "short-log", Ref: "recent"})
		h.clock.Advance(25 * time.Minute)
		Expect(readAll(h.store.Open(ctx, a.ID))).To(Equal(lifecycleBody))
		opts := artifact.ExpireOptions{Policies: map[string]artifact.Policy{"short-log": {IdleWindow: 30 * time.Minute}}}
		h.clock.Advance(10 * time.Minute)
		report, err := h.store.Expire(ctx, opts)
		Expect(err).NotTo(HaveOccurred())
		Expect(report.Deleted).To(BeZero())
		h.clock.Advance(21 * time.Minute)
		report, err = h.store.Expire(ctx, opts)
		Expect(err).NotTo(HaveOccurred())
		Expect(report.Deleted).To(Equal(1))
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

	It("fetches once for concurrent opens of a blob missing from the backend", func() {
		current, err := h.store.List(ctxA, artifact.Filter{Kind: "github-artifact"})
		Expect(err).NotTo(HaveOccurred())
		Expect(current).To(HaveLen(1))
		Expect(os.Remove(filepath.Join(h.dir, current[0].Path))).To(Succeed())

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
		// Every opener has to reach the in-flight fetch before it completes.
		time.Sleep(300 * time.Millisecond)
		close(release)
		wg.Wait()

		Expect(fake.seen()).To(HaveLen(1))
		Expect(bodies).To(HaveEach(Equal(fake.body)))
	})

	DescribeTable("discards rehydrated content when the row changes during the fetch",
		func(remove bool) {
			a := saveBody(h, ctxA, artifact.SaveRequest{
				Kind: "github-artifact", Ref: CurrentSpecReport().LeafNodeText,
				Upstream: &artifact.Upstream{Kind: "github", URL: "https://example.invalid/run-2"},
			})
			dir := filepath.Dir(filepath.Join(h.dir, a.Path))
			Expect(os.Remove(filepath.Join(h.dir, a.Path))).To(Succeed())
			release := make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			DeferCleanup(unblock)
			fake.reset(release)
			done := make(chan error, 1)
			go func() {
				_, rc, err := h.store.Open(ctxA, a.ID)
				if rc != nil {
					err = rc.Close()
				}
				done <- err
			}()
			Eventually(fake.seen).Should(HaveLen(1))
			replacement := "replacement"
			if remove {
				Expect(h.store.Delete(ctxA, a.ID)).To(Succeed())
			} else {
				_, err := h.store.Save(ctxA, artifact.SaveRequest{
					Kind: a.Kind, Ref: a.Ref, Body: strings.NewReader(replacement), Compress: true,
				})
				Expect(err).NotTo(HaveOccurred())
			}
			before, err := os.ReadDir(dir)
			Expect(err).NotTo(HaveOccurred())
			unblock()
			Eventually(done).Should(Receive(MatchError(ContainSubstring("changed or deleted during rehydration"))))
			after, err := os.ReadDir(dir)
			Expect(err).NotTo(HaveOccurred())
			Expect(after).To(Equal(before))
			if !remove {
				Expect(readAll(h.store.Open(ctxA, a.ID))).To(Equal([]byte(replacement)))
			}
		},
		Entry("concurrent compressed save", false),
		Entry("concurrent delete", true),
	)
})
