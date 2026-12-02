package artifact

import (
	"context"
	"embed"

	"github.com/flanksource/commons-db/migrate"
)

// MigrationName is the bundle name the artifacts schema is applied under.
const MigrationName = "commons-db-artifact"

//go:embed schema/*.hcl
var schemaFS embed.FS

// Migrate applies the artifacts table. It manages only what it declares, so it
// shares a database with other bundles; opts (for example migrate.WithExclude)
// are applied after the bundle's own name and directory.
func Migrate(ctx context.Context, dsn string, opts ...migrate.Option) error {
	return migrate.Apply(ctx, dsn, schemaFS,
		append([]migrate.Option{migrate.WithDir("schema"), migrate.WithName(MigrationName)}, opts...)...)
}
