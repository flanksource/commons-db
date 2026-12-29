package query

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type listProvider struct {
	sampleTestProvider
	names []string
}

func (listProvider) Type() string { return "registry-list" }

var _ = Describe("AddProvider", func() {
	It("removes a provider that cannot be compared, and not one that replaced it", func() {
		removeFirst := AddProvider(listProvider{names: []string{"first"}})
		removeSecond := AddProvider(listProvider{names: []string{"second"}})
		removeFirst()
		kept, err := GetProvider("registry-list")
		Expect(err).NotTo(HaveOccurred())
		Expect(kept.(listProvider).names).To(Equal([]string{"second"}))
		removeSecond()
		_, err = GetProvider("registry-list")
		Expect(err).To(HaveOccurred())
	})
})
