schema "public" {}

// tenant_id has no foreign key here: each consumer adds one to its own
// tenants table in its own bundle.
table "artifacts" {
  schema = schema.public

  column "id" {
    null = false
    type = uuid
  }
  column "tenant_id" {
    null = false
    type = uuid
  }
  column "kind" {
    null = false
    type = text
  }
  column "ref" {
    null = false
    type = text
  }
  column "owner_kind" {
    null = true
    type = text
  }
  column "owner_id" {
    null = true
    type = text
  }
  column "created_by" {
    null = true
    type = text
  }
  column "filename" {
    null = true
    type = text
  }
  column "content_type" {
    null = true
    type = text
  }
  column "size" {
    null = false
    type = bigint
  }
  // sha256 of the uncompressed bytes.
  column "checksum" {
    null = false
    type = text
  }
  // Backend key; NULL when the content is inline or the blob was deleted.
  column "path" {
    null = true
    type = text
  }
  column "content" {
    null = true
    type = bytea
  }
  column "compression" {
    null = true
    type = text
  }
  column "upstream_kind" {
    null = true
    type = text
  }
  column "upstream_url" {
    null = true
    type = text
  }
  column "upstream_etag" {
    null = true
    type = text
  }
  column "created_at" {
    null    = false
    type    = timestamptz
    default = sql("now()")
  }
  column "updated_at" {
    null    = false
    type    = timestamptz
    default = sql("now()")
  }
  column "last_accessed_at" {
    null    = false
    type    = timestamptz
    default = sql("now()")
  }
  column "expires_at" {
    null = true
    type = timestamptz
  }
  column "blob_deleted_at" {
    null = true
    type = timestamptz
  }

  primary_key {
    columns = [column.id]
  }

  index "artifacts_tenant_kind_ref_key" {
    unique  = true
    columns = [column.tenant_id, column.kind, column.ref]
  }
  index "artifacts_tenant_owner_idx" {
    columns = [column.tenant_id, column.owner_kind, column.owner_id]
  }
  index "artifacts_expires_at_idx" {
    columns = [column.expires_at]
  }
  index "artifacts_kind_last_accessed_at_idx" {
    columns = [column.kind, column.last_accessed_at]
  }
  // One artifact owns each backend object, so deleting its blob never removes another's.
  index "artifacts_path_key" {
    unique  = true
    columns = [column.path]
    where   = "path IS NOT NULL"
  }

  check "artifacts_content_check" {
    expr = "(blob_deleted_at IS NOT NULL) OR (path IS NOT NULL) OR (content IS NOT NULL)"
  }
}
