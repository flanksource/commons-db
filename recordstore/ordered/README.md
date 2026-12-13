# Read-only ordered recordstore sources

Wrap an existing SQLite or NDJSON recordstore using `ordered.New(backend, mapper)`. The mapper turns a row into a typed Clicky record and can return a stable logical ID and a revision. The adapter takes the order from the committed recordstore sequence and uses the sequence as the ID for an unkeyed row. A partition is a recordstore stream ID.

Open the reader with `sqlite.OpenPageReader` or `ndjson.OpenPageReader`. Both expose only page reads and `Close`. SQLite reads each page and its generation within a query-only transaction. NDJSON reads the committed sidecar and data file and leaves expired files for the writer to clean up. Plain NDJSON pages seek to the requested sequence. Sealed compression formats may require decoding the prefix of the file. Forward paging returns `recordstore.ErrPageCursorExpired` if retention removed rows after the requested cursor.

The runnable examples in [`source_test.go`](source_test.go) create isolated stores, page across sparse SQLite sequences, and read plain or sealed NDJSON. Run them from the `recordstore` module directory.

```sh
gavel test ./ordered --framework ginkgo
```
