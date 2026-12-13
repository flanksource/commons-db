// Command binsize is a recordstore consumer whose build tags add each
// optional format: the report command builds it once per tag set to measure
// what each costs a consumer in compile time, link time and binary size.
//
// With no tags it links the ndjson and sqlite backends, the baseline every
// variant adds to. Tags: parquet (arrow-go parquet codecs), duckdbparquet
// (DuckDB parquet codecs), duckdb (DuckDB backend).
package main

import (
	"fmt"

	"github.com/flanksource/commons-db/recordstore/ndjson"
	"github.com/flanksource/commons-db/recordstore/spool"
	"github.com/flanksource/commons-db/recordstore/sqlite"
)

// linked keeps every variant's entry points reachable, so the linker keeps
// what a consumer calling them would keep.
var linked = []any{ndjson.New, sqlite.Open}

func main() {
	fmt.Println(len(linked), spool.Formats(), ndjson.SealedFormats())
}
