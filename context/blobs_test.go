package context

import (
	gocontext "context"

	"github.com/flanksource/commons-db/artifact"
	"github.com/flanksource/commons-db/fs"
	"github.com/google/uuid"
	"github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gorm.io/gorm"
)

var _ = ginkgo.Describe("Context.Blobs", func() {
	ginkgo.It("fails with ErrNoStore until WithBlobs attaches a store that plain derived contexts also see", func() {
		store, err := artifact.New(artifact.Options{
			DB:         &gorm.DB{},
			Backend:    artifact.FromFilesystem(fs.NewLocalFS(ginkgo.GinkgoT().TempDir())),
			Tenant:     func(gocontext.Context) (uuid.UUID, error) { return uuid.New(), nil },
			WithTenant: func(ctx gocontext.Context, _ uuid.UUID) gocontext.Context { return ctx },
		})
		Expect(err).NotTo(HaveOccurred())

		_, err = New().Blobs()
		Expect(err).To(MatchError(artifact.ErrNoStore))

		ctx := New().WithBlobs(store)
		Expect(ctx.Blobs()).To(BeIdenticalTo(store))
		derived, cancel := gocontext.WithCancel(ctx)
		defer cancel()
		Expect(artifact.Blobs(derived)).To(BeIdenticalTo(store))
	})
})
