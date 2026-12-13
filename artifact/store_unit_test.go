package artifact_test

import (
	"context"
	"math"
	"strings"
	"time"

	"github.com/flanksource/commons-db/artifact"
	"github.com/flanksource/commons-db/fs"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gorm.io/gorm"
)

var _ = Describe("Store construction", func() {
	complete := func() artifact.Options {
		return artifact.Options{
			DB:         &gorm.DB{},
			Backend:    artifact.FromFilesystem(fs.NewLocalFS(GinkgoT().TempDir())),
			Tenant:     tenantOf,
			WithTenant: scopeTenant,
		}
	}

	DescribeTable("New rejects options missing a required dependency",
		func(field string, clear func(*artifact.Options)) {
			opts := complete()
			clear(&opts)
			_, err := artifact.New(opts)
			Expect(err).To(MatchError(ContainSubstring(field)))
		},
		Entry("DB", "DB", func(o *artifact.Options) { o.DB = nil }),
		Entry("Backend", "Backend", func(o *artifact.Options) { o.Backend = nil }),
		Entry("Tenant", "Tenant", func(o *artifact.Options) { o.Tenant = nil }),
		Entry("WithTenant", "WithTenant", func(o *artifact.Options) { o.WithTenant = nil }),
	)

	DescribeTable("New rejects an InlineMax the inline probe cannot add one to",
		func(inlineMax int64) {
			opts := complete()
			opts.InlineMax = inlineMax
			_, err := artifact.New(opts)
			Expect(err).To(MatchError(ContainSubstring("InlineMax")))
		},
		Entry("negative", int64(-1)),
		Entry("math.MaxInt64", int64(math.MaxInt64)),
	)

	It("New accepts the zero default and an ordinary InlineMax", func() {
		for _, inlineMax := range []int64{0, 1, math.MaxInt64 - 1} {
			opts := complete()
			opts.InlineMax = inlineMax
			_, err := artifact.New(opts)
			Expect(err).NotTo(HaveOccurred(), "InlineMax %d", inlineMax)
		}
	})

	It("Blobs fails with ErrNoStore until a store is attached, then returns it", func() {
		_, err := artifact.Blobs(context.Background())
		Expect(err).To(MatchError(artifact.ErrNoStore))

		store, err := artifact.New(complete())
		Expect(err).NotTo(HaveOccurred())
		got, err := artifact.Blobs(artifact.WithStore(context.Background(), store))
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(BeIdenticalTo(store))
	})

	Describe("CacheProvider", func() {
		DescribeTable("rejects unsafe artifact kinds and negative expiry", func(opts artifact.CacheOptions, want string) {
			store, err := artifact.New(complete())
			Expect(err).NotTo(HaveOccurred())
			_, err = store.CacheProvider(opts)
			Expect(err).To(MatchError(ContainSubstring(want)))
		},
			Entry("missing kind", artifact.CacheOptions{}, "kind"),
			Entry("path traversal", artifact.CacheOptions{Kind: "../other"}, "kind"),
			Entry("escaped separator", artifact.CacheOptions{Kind: "cache%2Fother"}, "kind"),
			Entry("backslash", artifact.CacheOptions{Kind: `cache\other`}, "kind"),
			Entry("negative TTL", artifact.CacheOptions{Kind: "cache", TTL: -time.Second}, "TTL"),
		)

		It("resolves the tenant from each context before choosing a namespace", func() {
			store, err := artifact.New(complete())
			Expect(err).NotTo(HaveOccurred())
			first, err := store.CacheProvider(artifact.CacheOptions{Kind: "logs"})
			Expect(err).NotTo(HaveOccurred())
			second, err := store.CacheProvider(artifact.CacheOptions{Kind: "reports"})
			Expect(err).NotTo(HaveOccurred())
			_, err = first.Namespace(context.Background())
			Expect(err).To(MatchError(errNoTenant))

			ctxA, ctxB := withTenant(context.Background(), uuid.New()), withTenant(context.Background(), uuid.New())
			namespaceA, err := first.Namespace(ctxA)
			Expect(err).NotTo(HaveOccurred())
			Expect(namespaceA).NotTo(BeEmpty())
			Expect(first.Namespace(ctxA)).To(Equal(namespaceA))
			Expect(first.Namespace(ctxB)).NotTo(Equal(namespaceA))
			Expect(second.Namespace(ctxA)).NotTo(Equal(namespaceA))
		})
	})
})

var _ = Describe("FromFilesystem", func() {
	It("round-trips a blob and reports a missing key as ErrBlobNotFound", func() {
		ctx := context.Background()
		backend := artifact.FromFilesystem(fs.NewLocalFS(GinkgoT().TempDir()))
		const key, body = "a/b/c", "payload"

		Expect(backend.Write(ctx, key, strings.NewReader(body))).To(Succeed())
		rc, err := backend.Read(ctx, key)
		Expect(err).NotTo(HaveOccurred())
		Expect(readAll(&artifact.Artifact{}, rc, err)).To(Equal([]byte(body)))

		Expect(backend.Delete(ctx, key)).To(Succeed())
		_, err = backend.Read(ctx, key)
		Expect(err).To(MatchError(artifact.ErrBlobNotFound))
	})
})
