# Module release preparation

The root, `plugin`, `recordstore`, `tracing`, and `cmd/query` share every release. Auto Release includes `recordstore/parquet` and `recordstore/duckdb` independently when their directories differ from the last root release tag. A DuckDB-only release keeps its existing Parquet requirement. Valkey support lives in the root module under `lease/redis` and has no separate tag.

Run these commands from the repository root to prepare and verify a release locally:

```sh
export GOWORK=off
go test ./.github/scripts/release-modules
node .github/scripts/changed-modules.mjs release
# Copy the modules output into GO_MODULES, for example
GO_MODULES=". plugin recordstore tracing cmd/query recordstore/duckdb"
go run ./.github/scripts/release-modules --modules "$GO_MODULES" v0.1.60
make tidy GO_MODULES="$GO_MODULES"
make tidy-check GO_MODULES="$GO_MODULES"
go run ./.github/scripts/release-modules --modules "$GO_MODULES" --check v0.1.60
git diff --check
```

Replace `v0.1.60` with the intended release version. Preparation edits sibling requirements between selected modules in their `go.mod` files. `make tidy` regenerates module metadata; `make tidy-check` checks that it has stabilized. The final `--check` verifies that selected sibling requirements still match the release version and never writes files.

These commands use the checkout's existing sibling replacements because the new tags do not exist yet. They verify release preparation; standalone dependency resolution must also be checked against the published modules after release.

The workflow supports a manual run and always checks out `main`. Publishing remains a workflow step; the commands above do not create tags or push commits.
