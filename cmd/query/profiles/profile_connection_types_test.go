package profiles

import (
	"context"
	"encoding/json"

	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/query"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("the connection types a listed profile offers", func() {
	list := func(profiles ...query.Profile) map[string]profileItem {
		store, err := NewFileStore(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		for _, profile := range profiles {
			Expect(store.Save(context.Background(), profile)).To(Succeed())
		}
		listed, err := store.List(context.Background())
		Expect(err).NotTo(HaveOccurred())
		items := newProfileItems(context.Background(), store, listed)
		byName := map[string]profileItem{}
		for _, item := range items {
			byName[item.Name] = item
		}
		return byName
	}

	It("names the types the effective provider can run against, through imports", func() {
		items := list(
			query.Profile{Name: "base", Provider: query.ProviderConfig{Type: "opensearch"}},
			query.Profile{Name: "child", Imports: []string{"base"}},
			query.Profile{Name: "bespoke", Provider: query.ProviderConfig{Type: "no-such-provider"}},
		)
		Expect(items["base"].ConnectionTypes).To(ConsistOf(models.ConnectionTypeOpenSearch, models.ConnectionTypeElasticSearch))
		Expect(items["child"].ConnectionTypes).To(Equal(items["base"].ConnectionTypes))
		Expect(items["bespoke"].ConnectionTypes).To(BeEmpty())
	})

	It("is carried on the list document as connectionTypes", func() {
		items := list(query.Profile{Name: "base", Provider: query.ProviderConfig{Type: "postgres"}})
		document, err := json.Marshal(items["base"])
		Expect(err).NotTo(HaveOccurred())
		Expect(string(document)).To(ContainSubstring(`"connectionTypes":["postgres"]`))
	})
})
