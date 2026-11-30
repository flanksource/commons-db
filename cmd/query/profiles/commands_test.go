package profiles

import (
	"context"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/profilestore"
	"github.com/flanksource/commons-db/query/schema"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("the connections a CLI run offers to choose from", func() {
	spans := query.Profile{Name: "spans", Provider: query.ProviderConfig{Type: "opentelemetry"}}

	newService := func(list func(types []string) ([]*models.Connection, error)) *Service {
		store, err := NewFileStore(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		service, err := New(Options{
			Store:           func() (profilestore.Store, error) { return store, nil },
			Context:         func() dbcontext.Context { return dbcontext.New() },
			DecodeBody:      func(_ context.Context, body map[string]any) (map[string]any, error) { return body, nil },
			ListConnections: list,
		})
		Expect(err).NotTo(HaveOccurred())
		return service
	}

	It("offers only connections the provider can run against, by reference", func() {
		var asked []string
		service := newService(func(types []string) ([]*models.Connection, error) {
			asked = types
			return []*models.Connection{
				{Name: "traces", Namespace: "tenant-x", Type: models.ConnectionTypeOpenTelemetry},
				{Name: "warehouse", Type: models.ConnectionTypePostgres},
				{Name: "search", Type: models.ConnectionTypeOpenSearch},
			}, nil
		})
		types, ok := schema.ProviderConnectionTypes(spans.Provider.Type)
		Expect(ok).To(BeTrue())

		candidates, err := service.callerConnections(spans)
		Expect(err).NotTo(HaveOccurred())
		references := make([]string, 0, len(candidates))
		for _, candidate := range candidates {
			references = append(references, connectionReference(candidate))
			Expect(types).To(ContainElement(candidate.Type))
		}
		Expect(asked).To(Equal(types))
		Expect(references).NotTo(ContainElement("connection://warehouse"))
		Expect(references).To(ContainElement("connection://tenant-x/traces"))
	})

	It("says so when no connection could serve the profile", func() {
		service := newService(func([]string) ([]*models.Connection, error) {
			return []*models.Connection{{Name: "warehouse", Type: models.ConnectionTypePostgres}}, nil
		})
		_, err := service.callerConnections(spans)
		Expect(err).To(MatchError(ContainSubstring(`profile "spans" needs a connection of type`)))
	})

	It("fails loudly when the service was given no way to list connections", func() {
		_, err := newService(nil).callerConnections(spans)
		Expect(err).To(MatchError(`profile "spans": listing connections is not configured`))
	})
})
