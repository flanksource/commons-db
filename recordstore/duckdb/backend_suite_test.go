package duckdb_test

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestDuckDB(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Record Store DuckDB Suite")
}
