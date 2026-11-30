package searchactivity_test

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestSearchActivity(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Search activity")
}
