//go:build duckdb

package main

import "github.com/flanksource/commons-db/recordstore/duckdb"

func init() { linked = append(linked, duckdb.Open) }
