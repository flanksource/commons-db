// Package schema applies the artifacts table. It is a package apart from artifact so that
// artifact, which commons-db's context imports for Context.Blobs, does not import migrate:
// migrate's own tests import dbtest, which imports context.
package schema

import (
	"context"
	"embed"

	"github.com/flanksource/commons-db/migrate"
)

// Name is the bundle name the artifacts schema is applied under.
const Name = "commons-db-artifact"

//go:embed *.hcl
var files embed.FS

// Migrate applies the artifacts table. It manages only what it declares, so it shares a
// database with other bundles; opts (for example migrate.WithExclude) are applied after the
// bundle's own name and directory.
func Migrate(ctx context.Context, dsn string, opts ...migrate.Option) error {
	return migrate.Apply(ctx, dsn, files,
		append([]migrate.Option{migrate.WithDir("."), migrate.WithName(Name)}, opts...)...)
}
