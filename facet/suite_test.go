package facet_test

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestFacet(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Facet Suite")
}
