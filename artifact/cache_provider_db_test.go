package artifact_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/flanksource/commons-db/artifact"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var errCacheBackendRead = errors.New("cache test backend temporarily unavailable")

type cacheTestBackend struct {
	artifact.Backend
	broken atomic.Bool
}

func (b *cacheTestBackend) Read(ctx context.Context, key string) (io.ReadCloser, error) {
	if b.broken.Load() {
		return nil, errCacheBackendRead
	}
	return b.Backend.Read(ctx, key)
}

func cachedBody(provider *artifact.CacheProvider, ctx context.Context, key string) string {
	GinkgoHelper()
	rc, found, err := provider.Read(ctx, key)
	Expect(err).NotTo(HaveOccurred())
	Expect(found).To(BeTrue())
	Expect(rc).NotTo(BeNil())
	defer func() { Expect(rc.Close()).To(Succeed()) }()
	body, err := io.ReadAll(rc)
	Expect(err).NotTo(HaveOccurred())
	return string(body)
}

var _ = Describe("Artifact cache provider", Ordered, Label("db"), func() {
	const kind = "run-logs.cache"
	var h *harness
	var ctxA, ctxB context.Context
	var provider *artifact.CacheProvider
	var backend *cacheTestBackend

	BeforeAll(func() {
		h = newHarness("artifact_cache_provider", func(opts *artifact.Options) {
			backend = &cacheTestBackend{Backend: opts.Backend}
			opts.Backend = backend
		})
		ctxA, ctxB = withTenant(context.Background(), uuid.New()), withTenant(context.Background(), uuid.New())
		var err error
		provider, err = h.store.CacheProvider(artifact.CacheOptions{Kind: kind, ContentType: "application/octet-stream"})
		Expect(err).NotTo(HaveOccurred())
	})

	DescribeTable("keeps every cache body in the external backend without compression", func(key, body string) {
		Expect(provider.Write(ctxA, key, strings.NewReader(body))).To(Succeed())
		saved, rc, err := h.store.OpenRef(ctxA, kind, key)
		Expect(err).NotTo(HaveOccurred())
		Expect(rc.Close()).To(Succeed())
		stored, err := h.row(saved.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(stored.Path).NotTo(BeNil())
		Expect(stored.Content).To(BeNil())
		Expect(stored.Compression).To(BeNil())
		Expect(saved.ContentType).To(Equal("application/octet-stream"))
		Expect(os.ReadFile(filepath.Join(h.dir, *stored.Path))).To(Equal([]byte(body)))
		Expect(cachedBody(provider, ctxA, key)).To(Equal(body))
	}, Entry("tiny", "tiny", "short"), Entry("empty", "empty", ""))

	It("scopes each operation to the tenant of its own context", func() {
		const key = "shared-reference"
		Expect(provider.Write(ctxA, key, strings.NewReader("tenant A"))).To(Succeed())
		rc, found, err := provider.Read(ctxB, key)
		Expect(err).NotTo(HaveOccurred())
		Expect(found).To(BeFalse())
		Expect(rc).To(BeNil())
		Expect(provider.Write(ctxB, key, strings.NewReader("tenant B"))).To(Succeed())
		Expect(cachedBody(provider, ctxA, key)).To(Equal("tenant A"))
		Expect(cachedBody(provider, ctxB, key)).To(Equal("tenant B"))
		_, _, err = provider.Read(context.Background(), key)
		Expect(err).To(MatchError(errNoTenant))
		Expect(provider.Write(context.Background(), key, strings.NewReader("unscoped"))).To(MatchError(errNoTenant))
	})

	It("misses at the TTL boundary before the expiration sweeper runs", func() {
		const key, ttl = "expires", time.Minute
		expiring, err := h.store.CacheProvider(artifact.CacheOptions{Kind: kind, TTL: ttl})
		Expect(err).NotTo(HaveOccurred())
		Expect(expiring.Write(ctxA, key, strings.NewReader("temporary"))).To(Succeed())
		a, rc, err := h.store.OpenRef(ctxA, kind, key)
		Expect(err).NotTo(HaveOccurred())
		Expect(rc.Close()).To(Succeed())
		Expect(a.ExpiresAt).To(HaveValue(BeTemporally("==", h.clock.Now().Add(ttl))))
		h.clock.Advance(ttl)
		backend.broken.Store(true)
		rc, found, err := expiring.Read(ctxA, key)
		backend.broken.Store(false)
		Expect(err).NotTo(HaveOccurred())
		Expect(found).To(BeFalse())
		Expect(rc).To(BeNil())
		Expect(expiring.Write(ctxA, key, strings.NewReader("refreshed"))).To(Succeed())
		Expect(cachedBody(expiring, ctxA, key)).To(Equal("refreshed"))
	})

	It("reports a missing backend object as a cache miss", func() {
		const key = "deleted-blob"
		Expect(provider.Write(ctxA, key, strings.NewReader("lost object"))).To(Succeed())
		saved, rc, err := h.store.OpenRef(ctxA, kind, key)
		Expect(err).NotTo(HaveOccurred())
		Expect(rc.Close()).To(Succeed())
		Expect(os.Remove(filepath.Join(h.dir, saved.Path))).To(Succeed())
		rc, found, err := provider.Read(ctxA, key)
		Expect(err).NotTo(HaveOccurred())
		Expect(found).To(BeFalse())
		Expect(rc).To(BeNil())
	})

	It("propagates backend read failures", func() {
		const key = "unavailable-blob"
		Expect(provider.Write(ctxA, key, strings.NewReader("stored object"))).To(Succeed())
		backend.broken.Store(true)
		DeferCleanup(backend.broken.Store, false)
		_, found, err := provider.Read(ctxA, key)
		Expect(found).To(BeFalse())
		Expect(err).To(MatchError(errCacheBackendRead))
	})

	DescribeTable("detects corrupted backend content as the client reads", func(key, corrupt string) {
		Expect(provider.Write(ctxA, key, strings.NewReader("abcd"))).To(Succeed())
		saved, original, err := h.store.OpenRef(ctxA, kind, key)
		Expect(err).NotTo(HaveOccurred())
		Expect(original.Close()).To(Succeed())
		Expect(os.WriteFile(filepath.Join(h.dir, saved.Path), []byte(corrupt), 0o600)).To(Succeed())
		rc, found, err := provider.Read(ctxA, key)
		Expect(err).NotTo(HaveOccurred())
		Expect(found).To(BeTrue())
		defer func() { Expect(rc.Close()).To(Succeed()) }()
		_, err = io.ReadAll(rc)
		Expect(err).To(MatchError(artifact.ErrCorruptContent))
	}, Entry("truncated", "short-blob", "abc"), Entry("same-size replacement", "checksum-mismatch", "4321"), Entry("oversized", "long-blob", "abcde"))
})
