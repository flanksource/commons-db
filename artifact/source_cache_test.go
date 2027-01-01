package artifact_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/flanksource/commons-db/artifact"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// sharedCopies is a blob.Provider in memory, partitioned by the context tenant.
type sharedCopies struct {
	mu      sync.Mutex
	content map[string]string
}

func (s *sharedCopies) Namespace(ctx context.Context) (string, error) {
	tenant, err := tenantOf(ctx)
	return tenant.String(), err
}

func (s *sharedCopies) Read(ctx context.Context, key string) (io.ReadCloser, bool, error) {
	namespace, err := s.Namespace(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	content, found := s.content[namespace+key]
	if err != nil || !found {
		return nil, false, err
	}
	return io.NopCloser(strings.NewReader(content)), true, nil
}

func (s *sharedCopies) Write(ctx context.Context, key string, body io.Reader) error {
	namespace, err := s.Namespace(ctx)
	if err != nil {
		return err
	}
	content, err := io.ReadAll(body)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.content[namespace+key] = string(content)
	return err
}

var _ = Describe("SourceCache", func() {
	const key = "https://forge.example.org/attachments/1"
	var (
		ctx    context.Context
		dir    string
		shared *sharedCopies
		loads  atomic.Int32
	)
	source := func(content string) artifact.Source {
		return artifact.Source{Key: key, Load: func(_ context.Context, w io.Writer) error {
			loads.Add(1)
			_, err := io.WriteString(w, content)
			return err
		}}
	}
	newCache := func(change func(*artifact.SourceCacheOptions)) *artifact.SourceCache {
		GinkgoHelper()
		opts := artifact.SourceCacheOptions{Dir: dir, Provider: shared}
		if change != nil {
			change(&opts)
		}
		cache, err := artifact.NewSourceCache(opts)
		Expect(err).NotTo(HaveOccurred())
		return cache
	}
	read := func(ctx context.Context, cache *artifact.SourceCache, from artifact.Source) string {
		GinkgoHelper()
		file, _, err := cache.Open(ctx, from)
		Expect(err).NotTo(HaveOccurred())
		defer func() { Expect(file.Close()).To(Succeed()) }()
		content, err := io.ReadAll(file)
		Expect(err).NotTo(HaveOccurred())
		return string(content)
	}

	BeforeEach(func() {
		ctx, dir = withTenant(context.Background(), uuid.New()), filepath.Join(GinkgoT().TempDir(), "sources")
		shared = &sharedCopies{content: map[string]string{}}
		loads.Store(0)
	})

	It("loads once, then serves the local and the shared copy", func() {
		cache := newCache(nil)
		Expect(read(ctx, cache, source("image"))).To(Equal("image"))
		Expect(read(ctx, cache, source("changed"))).To(Equal("image"))
		dir = filepath.Join(GinkgoT().TempDir(), "another-replica")
		Expect(read(ctx, newCache(nil), source("changed"))).To(Equal("image"))
		Expect(loads.Load()).To(BeEquivalentTo(1))
	})

	It("loads again after both copies are gone", func() {
		cache := newCache(nil)
		read(ctx, cache, source("image"))
		shared.content = map[string]string{}
		Expect(cache.Prune(ctx, time.Now().Add(time.Hour))).To(Succeed())
		Expect(read(ctx, cache, source("image"))).To(Equal("image"))
		Expect(loads.Load()).To(BeEquivalentTo(2))
	})

	It("never serves one tenant another's copy", func() {
		cache := newCache(nil)
		Expect(read(ctx, cache, source("private"))).To(Equal("private"))
		Expect(read(withTenant(context.Background(), uuid.New()), cache, source("theirs"))).To(Equal("theirs"))
		_, _, err := cache.Open(context.Background(), source("none"))
		Expect(err).To(MatchError(errNoTenant))
	})

	It("loads concurrent misses once", func() {
		cache, release := newCache(nil), make(chan struct{})
		slow := artifact.Source{Key: key, Load: func(_ context.Context, w io.Writer) error {
			loads.Add(1)
			<-release
			_, err := io.WriteString(w, "image")
			return err
		}}
		var group sync.WaitGroup
		for range 8 {
			group.Go(func() {
				defer GinkgoRecover()
				Expect(read(ctx, cache, slow)).To(Equal("image"))
			})
		}
		Eventually(loads.Load).Should(BeEquivalentTo(1))
		close(release)
		group.Wait()
		Expect(loads.Load()).To(BeEquivalentTo(1))
	})

	It("refuses an oversized source and keeps nothing of a failed load", func() {
		cache := newCache(func(o *artifact.SourceCacheOptions) { o.MaxSize = 5 })
		_, _, err := cache.Open(ctx, source("123456"))
		Expect(err).To(MatchError(artifact.ErrTooLarge))
		failed := errors.New("source is down")
		_, _, err = cache.Open(ctx, artifact.Source{Key: key, Load: func(_ context.Context, w io.Writer) error {
			_, _ = io.WriteString(w, "123")
			return failed
		}})
		Expect(err).To(MatchError(failed))
		Expect(shared.content).To(BeEmpty())
		Expect(read(ctx, cache, source("12345"))).To(Equal("12345"))
	})

	It("applies its size limit to copies already kept", func() {
		read(ctx, newCache(nil), source("123456"))
		small := func(o *artifact.SourceCacheOptions) { o.MaxSize = 5 }
		_, _, err := newCache(small).Open(ctx, source("123456"))
		Expect(err).To(MatchError(artifact.ErrTooLarge), "local copy")
		dir = filepath.Join(GinkgoT().TempDir(), "another-replica")
		_, _, err = newCache(small).Open(ctx, source("123456"))
		Expect(err).To(MatchError(artifact.ErrTooLarge), "shared copy")
	})

	It("drops a local copy past its TTL", func() {
		cache := newCache(func(o *artifact.SourceCacheOptions) { o.TTL = time.Hour })
		read(ctx, cache, source("old"))
		shared.content = map[string]string{}
		copies, err := filepath.Glob(filepath.Join(dir, "*.blob"))
		Expect(err).NotTo(HaveOccurred())
		Expect(copies).To(HaveLen(1))
		expired := time.Now().Add(-2 * time.Hour)
		Expect(os.Chtimes(copies[0], expired, expired)).To(Succeed())
		Expect(read(ctx, cache, source("new"))).To(Equal("new"))
	})
})
