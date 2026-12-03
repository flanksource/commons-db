package artifact_test

import (
	"context"
	"testing/fstest"

	artifactschema "github.com/flanksource/commons-db/artifact/schema"
	"github.com/flanksource/commons-db/dbtest"
	"github.com/flanksource/commons-db/migrate"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// hostBundle stands in for a consumer's own schema bundle sharing the database.
const hostBundle = `
schema "public" {}
table "orgs" {
  schema = schema.public
  column "id" {
    null = false
    type = uuid
  }
  primary_key {
    columns = [column.id]
  }
}
`

var _ = Describe("Migrate", Label("db"), func() {
	It("is idempotent and coexists with a host bundle that adds its own FK onto artifacts", func() {
		ctx := context.Background()
		handle := dbtest.ForGinkgo(dbtest.Options{Name: "artifact_migrate"})
		dsn, db := handle.DSN(), handle.SQL()
		host := fstest.MapFS{"schema/host.hcl": {Data: []byte(hostBundle)}}
		applyHost := func() error {
			return migrate.Apply(ctx, dsn, host, migrate.WithDir("schema"), migrate.WithName("host"))
		}

		Expect(artifactschema.Migrate(ctx, dsn)).To(Succeed())
		Expect(applyHost()).To(Succeed())
		_, err := db.ExecContext(ctx, `ALTER TABLE artifacts ADD CONSTRAINT artifacts_tenant_fk
			FOREIGN KEY (tenant_id) REFERENCES orgs(id)`)
		Expect(err).NotTo(HaveOccurred())

		// The bundle owns the artifacts table, so an FK it does not declare is
		// dropped unless the host excludes it.
		Expect(artifactschema.Migrate(ctx, dsn, migrate.WithExclude("artifacts.artifacts_tenant_fk"))).To(Succeed())
		Expect(applyHost()).To(Succeed())

		var tables, fks int
		Expect(db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.tables
			WHERE table_schema = 'public' AND table_name IN ('artifacts', 'orgs')`).Scan(&tables)).To(Succeed())
		Expect(db.QueryRowContext(ctx, `SELECT count(*) FROM pg_constraint
			WHERE conname = 'artifacts_tenant_fk'`).Scan(&fks)).To(Succeed())
		Expect([]int{tables, fks}).To(Equal([]int{2, 1}))
	})
})
