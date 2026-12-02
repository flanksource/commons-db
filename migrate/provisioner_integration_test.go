package migrate_test

import (
	"context"
	"database/sql"
	"testing"
	"testing/fstest"

	"github.com/flanksource/commons-db/dbtest"
	"github.com/flanksource/commons-db/migrate"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestProvisioner(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Migration Provisioner Suite")
}

var _ = Describe("migration provisioner", Label("integration"), func() {
	It("runs instance reconciliation for every cloned database", func(ctx SpecContext) {
		GinkgoT().Setenv(dbtest.EnvCreate, "true")
		filesystem := fstest.MapFS{
			"schema.hcl": &fstest.MapFile{Data: []byte(`
schema "public" {}
table "clone_events" {
  schema = schema.public
  column "value" { type = text }
}`)},
			"always.sql": &fstest.MapFile{Data: []byte(`-- runs: always
INSERT INTO public.clone_events(value) VALUES ('reconciled')`)},
		}
		provisioner := migrate.NewProvisioner(filesystem, migrate.WithName("provisioner-integration"))

		first := dbtest.ForGinkgo(dbtest.Options{
			Name: "migrate_provisioner_first", Provisioner: provisioner,
		})
		second := dbtest.ForGinkgo(dbtest.Options{
			Name: "migrate_provisioner_second", Provisioner: provisioner,
		})

		Expect(cloneEventCount(ctx, first.SQL())).To(Equal(2))
		Expect(cloneEventCount(ctx, second.SQL())).To(Equal(2))
	})
})

func cloneEventCount(ctx context.Context, database *sql.DB) int {
	GinkgoHelper()
	var count int
	Expect(database.QueryRowContext(ctx, "SELECT count(*) FROM public.clone_events").Scan(&count)).To(Succeed())
	return count
}
