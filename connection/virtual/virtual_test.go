package virtual_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/flanksource/commons-db/connection/virtual"
	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestVirtual(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Virtual Connections Suite")
}

const (
	searchReference = "connection://env/opensearch"
	tracesReference = "connection://env/opentelemetry"
	clusterRef      = "connection://env/kubernetes"
	outsideRef      = "connection://other/db"
)

func fixed(connection models.Connection) func(dbcontext.Context) (*models.Connection, error) {
	return func(dbcontext.Context) (*models.Connection, error) { return &connection, nil }
}

var _ = Describe("a virtual connection registry", func() {
	search := virtual.Entry{Reference: searchReference, Type: models.ConnectionTypeOpenSearch, Default: true,
		Resolve: fixed(models.Connection{Name: "opensearch", Type: models.ConnectionTypeOpenSearch, URL: "https://search.example"})}
	traces := virtual.Entry{Reference: tracesReference, Type: models.ConnectionTypeOpenTelemetry, Default: true,
		Resolve: fixed(models.Connection{Name: "opentelemetry", Type: models.ConnectionTypeOpenTelemetry})}
	cluster := virtual.Entry{Reference: clusterRef, Type: models.ConnectionTypeKubernetes, Default: true,
		Resolve: fixed(models.Connection{Name: "kubernetes", Type: models.ConnectionTypeKubernetes, Properties: map[string]string{dbcontext.KubeContextProperty: "env-a"}})}

	attach := func(entries ...virtual.Entry) dbcontext.Context {
		registry, err := virtual.New(entries...)
		Expect(err).ToNot(HaveOccurred())
		return registry.Attach(dbcontext.NewContext(context.Background()))
	}

	DescribeTable("refuses an invalid entry set",
		func(want string, entries ...virtual.Entry) {
			_, err := virtual.New(entries...)
			Expect(err).To(MatchError(ContainSubstring(want)))
		},
		Entry("no reference", "has no reference", virtual.Entry{Type: models.ConnectionTypeOpenSearch, Resolve: search.Resolve}),
		Entry("no type", "has no type", virtual.Entry{Reference: searchReference, Resolve: search.Resolve}),
		Entry("no resolver", "has no resolver", virtual.Entry{Reference: searchReference, Type: models.ConnectionTypeOpenSearch}),
		Entry("a reference twice", "registered twice", search, virtual.Entry{Reference: searchReference, Type: models.ConnectionTypeElasticSearch, Resolve: search.Resolve}),
		Entry("two defaults of one type", "both the default opensearch connection", search,
			virtual.Entry{Reference: "connection://env/other", Type: models.ConnectionTypeOpenSearch, Default: true, Resolve: search.Resolve}),
	)

	It("resolves its references and hands every other one to the resolver it was attached over", func() {
		outside := &models.Connection{Name: "db", Type: models.ConnectionTypePostgres}
		registry, err := virtual.New(cluster)
		Expect(err).ToNot(HaveOccurred())
		ctx := registry.Attach(dbcontext.NewContext(context.Background()).WithConnectionResolver(func(_ dbcontext.Context, reference string) (*models.Connection, error) {
			if reference == outsideRef {
				return outside, nil
			}
			return nil, nil
		}))
		resolved, err := ctx.ConnectionResolver()(ctx, clusterRef)
		Expect(err).ToNot(HaveOccurred())
		Expect(resolved.Properties).To(HaveKeyWithValue(dbcontext.KubeContextProperty, "env-a"))
		Expect(ctx.ConnectionResolver()(ctx, outsideRef)).To(Equal(outside))
	})

	It("names the reference when its resolver fails", func() {
		failing := virtual.Entry{Reference: clusterRef, Type: models.ConnectionTypeKubernetes,
			Resolve: func(dbcontext.Context) (*models.Connection, error) { return nil, fmt.Errorf("no environment bound") }}
		ctx := attach(failing)
		_, err := ctx.ConnectionResolver()(ctx, clusterRef)
		Expect(err).To(MatchError(And(ContainSubstring(clusterRef), ContainSubstring("no environment bound"))))
	})

	DescribeTable("defaults a provider to the first connection type it can use that has a default",
		func(providerType, want string, entries ...virtual.Entry) {
			Expect(attach(entries...).DefaultConnection(providerType)).To(Equal(want))
		},
		Entry("k8s reads the cluster", "k8s", clusterRef, search, traces, cluster),
		Entry("opensearch reads the search connection", "opensearch", searchReference, search, traces, cluster),
		Entry("opentelemetry prefers its traces over a plain opensearch", "opentelemetry", tracesReference, search, traces, cluster),
		Entry("opentelemetry falls back to a default opensearch", "opentelemetry", searchReference, search, cluster),
		Entry("a provider with no default connection type gets none", "sql", "", search, traces, cluster),
	)

	It("does not default to an entry that is not marked default", func() {
		listed := cluster
		listed.Default = false
		Expect(attach(listed).DefaultConnection("k8s")).To(BeEmpty())
	})
})
