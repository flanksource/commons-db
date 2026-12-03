package query_test

import (
	"fmt"

	context "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/query"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("a profile with no connection of its own", func() {
	const providerType = "connection-defaults"
	const defaultReference = "connection://env/logs"
	defaults := func(_ context.Context, asked string) (string, error) {
		if asked == providerType {
			return defaultReference, nil
		}
		return "", nil
	}

	It("runs against the context's default for its provider type", func() {
		provider := &mockProvider{typ: providerType}
		query.RegisterProvider(provider)
		_, err := query.Execute(context.New().WithConnectionDefaults(defaults), query.Profile{Name: "defaulted", Provider: query.ProviderConfig{Type: providerType}})
		Expect(err).ToNot(HaveOccurred())
		Expect(provider.last.Connection).To(Equal(defaultReference))
	})

	It("keeps a connection the profile names", func() {
		provider := &mockProvider{typ: providerType}
		query.RegisterProvider(provider)
		const named = "connection://env/named"
		_, err := query.Execute(context.New().WithConnectionDefaults(defaults), query.Profile{Name: "named", Provider: query.ProviderConfig{Type: providerType, Connection: named}})
		Expect(err).ToNot(HaveOccurred())
		Expect(provider.last.Connection).To(Equal(named))
	})

	It("runs with no connection when the context has no default", func() {
		provider := &mockProvider{typ: providerType}
		query.RegisterProvider(provider)
		_, err := query.Execute(context.New(), query.Profile{Name: "ambient", Provider: query.ProviderConfig{Type: providerType}})
		Expect(err).ToNot(HaveOccurred())
		Expect(provider.last.Connection).To(BeEmpty())
	})

	It("fails when the default cannot be answered", func() {
		provider := &mockProvider{typ: providerType}
		query.RegisterProvider(provider)
		failing := func(context.Context, string) (string, error) { return "", fmt.Errorf("no environment bound") }
		_, err := query.Execute(context.New().WithConnectionDefaults(failing), query.Profile{Name: "failing", Provider: query.ProviderConfig{Type: providerType}})
		Expect(err).To(MatchError(ContainSubstring("no environment bound")))
	})
})
