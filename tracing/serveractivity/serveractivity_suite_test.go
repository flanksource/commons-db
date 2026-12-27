package serveractivity

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	_ "github.com/flanksource/commons-db/query/providers/sqlite"
)

func TestServerActivity(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Server Activity Trace Suite")
}
