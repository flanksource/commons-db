package profiles

import (
	"context"

	"github.com/flanksource/clicky"
	"github.com/flanksource/clicky/rpc"
	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/profilestore"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"
)

var _ = Describe("the profile list's connection filter", func() {
	var (
		os      = &models.Connection{ID: uuid.New(), Name: "OS", Namespace: "opensearch", Type: models.ConnectionTypeOpenSearch}
		gavel   = &models.Connection{ID: uuid.New(), Name: "gavel", Namespace: "default", Type: models.ConnectionTypePostgres}
		catalog = map[string]*models.Connection{
			// A bare name, a qualified name and an id all reach the same row.
			"connection://OS":            os,
			"connection://opensearch/OS": os,
			os.ID.String():               os,
			"connection://gavel":         gavel,
		}
		ctx = dbcontext.New().WithConnectionResolver(func(_ dbcontext.Context, reference string) (*models.Connection, error) {
			return catalog[reference], nil
		})
		profiles = []query.Profile{
			{Name: "Logs", Provider: query.ProviderConfig{Type: "opensearch", Connection: "connection://OS"}},
			{Name: "Spans", Provider: query.ProviderConfig{Type: "opensearch", Connection: "connection://opensearch/OS"}},
			{Name: "Sessions", Provider: query.ProviderConfig{Type: "postgres", Connection: "connection://gavel"}},
			{Name: "Child", Imports: []string{"Logs"}},
			{Name: "Rebased", Imports: []string{"Logs"}, Provider: query.ProviderConfig{Connection: "connection://gavel"}},
			{Name: "Inline", Provider: query.ProviderConfig{Type: "postgres", Connection: "postgres://db/app"}},
			{Name: "Bare", Provider: query.ProviderConfig{Type: "postgres"}},
			{Name: "Dangling", Imports: []string{"missing"}},
		}
	)

	filter := func(selection string) []string {
		store, err := NewFileStore(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		for _, profile := range profiles {
			Expect(store.Save(context.Background(), profile)).To(Succeed())
		}
		listed, err := store.List(context.Background())
		Expect(err).NotTo(HaveOccurred())
		kept, err := filterProfilesByConnection(ctx, store, listed, selection)
		Expect(err).NotTo(HaveOccurred())
		names := make([]string, len(kept))
		for i, profile := range kept {
			names[i] = profile.Name
		}
		return names
	}

	It("lists every profile when no connection is selected", func() {
		Expect(filter("")).To(HaveLen(len(profiles)))
	})

	DescribeTable("keeps the profiles whose effective connection is a selected one",
		func(selection string, want ...string) {
			names := filter(selection)
			Expect(names).To(ConsistOf(want))
		},
		Entry("by bare name, reaching a qualified reference and an import", "connection://OS", "Logs", "Spans", "Child"),
		Entry("by namespace and name", "connection://opensearch/OS", "Logs", "Spans", "Child"),
		Entry("by id", os.ID.String(), "Logs", "Spans", "Child"),
		Entry("with the winning connection of a profile that re-points an import", "connection://gavel", "Sessions", "Rebased"),
		Entry("as a union of several, ignoring blanks", " connection://gavel , ,connection://OS", "Logs", "Spans", "Child", "Sessions", "Rebased"),
		Entry("as nothing, for a connection that does not exist", "connection://gone"),
	)

	It("is offered by the profile list operation as a `connection` query parameter", func() {
		store, err := NewFileStore(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		service, err := New(Options{
			Store:      func() (profilestore.Store, error) { return store, nil },
			Context:    func() dbcontext.Context { return dbcontext.New() },
			DecodeBody: func(_ context.Context, body map[string]any) (map[string]any, error) { return body, nil },
		})
		Expect(err).NotTo(HaveOccurred())
		service.RegisterClicky()

		root := &cobra.Command{Use: "query"}
		clicky.GenerateCLI(root)
		spec, err := rpc.NewOpenAPIGenerator(nil).GenerateFromCobra(root)
		Expect(err).NotTo(HaveOccurred())

		var names []string
		for _, parameter := range spec.Paths["/api/v1/profiles"]["get"].Parameters {
			names = append(names, parameter.Name)
		}
		Expect(names).To(ContainElement("connection"))
	})

	It("hides profiles that run against no stored connection while a filter is active", func() {
		// Inline is a DSN, Bare names nothing, and Dangling imports a profile that
		// does not exist: none of them uses a selected connection.
		Expect(filter("connection://OS")).NotTo(Or(ContainElement("Inline"), ContainElement("Bare"), ContainElement("Dangling")))
	})
})
