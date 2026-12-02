package artifact_test

import (
	"context"
	"strings"

	"github.com/flanksource/commons-db/artifact"
	"github.com/flanksource/commons-db/fs"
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

	It("Blobs fails with ErrNoStore until a store is attached, then returns it", func() {
		_, err := artifact.Blobs(context.Background())
		Expect(err).To(MatchError(artifact.ErrNoStore))

		store, err := artifact.New(complete())
		Expect(err).NotTo(HaveOccurred())
		got, err := artifact.Blobs(artifact.WithStore(context.Background(), store))
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(BeIdenticalTo(store))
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
