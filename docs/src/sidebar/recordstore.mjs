// Sidebar for the Recordstore guide: src/content/docs/recordstore/ (plus the
// recordresults and sqlite pages, which serve and store record streams).
export default {
  label: "Recordstore",
  items: [
    { label: "Overview", slug: "recordstore/overview" },
    { label: "Concepts", slug: "recordstore/concepts" },
    { label: "Kinds and schemas", slug: "recordstore/kinds" },
    {
      label: "Backends",
      items: [
        { label: "Choosing a backend", slug: "recordstore/backends" },
        { label: "Memory", slug: "recordstore/backends/memory" },
        { label: "Valkey and Redis", slug: "recordstore/backends/valkey" },
        { label: "SQLite", slug: "recordstore/backends/sqlite" },
        { label: "ndjson", slug: "recordstore/backends/ndjson" },
        { label: "Parquet", slug: "recordstore/backends/parquet" },
        { label: "DuckDB", slug: "recordstore/backends/duckdb" },
        { label: "Replicated chunk log", slug: "recordstore/backends/chunklog" },
        { label: "Litestream replication", slug: "recordstore/backends/litestream" },
      ],
    },
    { label: "Settings and routing", slug: "recordstore/settings" },
    { label: "Following and indexing", slug: "recordstore/following" },
    { label: "Probes: cursor sources", slug: "recordstore/probes" },
    { label: "Multiple processes", slug: "recordstore/multi-process" },
    { label: "GitHub events", slug: "recordstore/github-events" },
    { label: "Writing a backend", slug: "recordstore/custom-backend" },
    { label: "Worked examples", slug: "recordstore/examples" },
    {
      label: "Serving results",
      items: [
        { label: "Opening a result store", slug: "recordresults/open" },
        { label: "Result types", slug: "recordresults/result-types" },
        { label: "Views", slug: "recordresults/views" },
        { label: "Serving over HTTP", slug: "recordresults/serving" },
        { label: "Stream refs", slug: "recordresults/stream-refs" },
      ],
    },
    {
      label: "SQLite",
      items: [
        { label: "sqlite.DB", slug: "sqlite/database" },
        { label: "sqlitetable", slug: "sqlite/sqlitetable" },
        { label: "The sqlite record file", slug: "sqlite/record-file" },
        { label: "Partitioned SQLite", slug: "sqlite/partitions" },
      ],
    },
  ],
};
