# Artifact-backed blob cache

Create a provider from an artifact store and dedicate a kind to the cache.

```go
provider, err := store.CacheProvider(artifact.CacheOptions{
    Kind:        "run-log-cache",
    ContentType: "application/octet-stream",
    TTL:         24 * time.Hour,
})
```

The provider uses the tenant resolved from each operation's context. Resolve `Namespace(ctx)` before looking up any local cached copy, and use that namespace with the application key. `Write(ctx, key, body)` stores the bytes uncompressed in the configured backend. A zero TTL retains the artifact until it is deleted or expires under an idle policy.

`Read(ctx, key)` returns a miss when the artifact is missing, its backend content is gone, or its TTL has elapsed. On a hit, read the returned stream through EOF and close it. The reader reports a size or SHA-256 mismatch as `artifact.ErrCorruptContent`. Other storage errors are returned to the caller.

Use `ExpireOptions{Kind: "run-log-cache"}` to limit an expiry job to this cache kind across tenants. The kind filter applies to both fixed TTLs and idle policies.

Run the integration examples from the commons-db module directory using a disposable database configured for `dbtest`.

```sh
gavel test ginkgo ./artifact/cache_provider_db_test.go --skip-hooks
```
