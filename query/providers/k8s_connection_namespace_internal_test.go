package providers

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/kubernetes/workload"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/types"
)

var _ = Describe("a Kubernetes connection scoped to a namespace", func() {
	const (
		scopedConnection = "connection://env/tenant-a"
		openConnection   = "connection://env/cluster"
		scopedNamespace  = "tenant-a"
	)
	resources := []workload.Resource{
		{Kind: "Deployment", Namespace: scopedNamespace, Name: "oipa"},
		{Kind: "Deployment", Namespace: "tenant-b", Name: "oipa"},
	}
	ctx := context.New().WithConnectionResolver(func(_ context.Context, reference string) (*models.Connection, error) {
		switch reference {
		case scopedConnection:
			return &models.Connection{Name: "tenant-a", Type: models.ConnectionTypeKubernetes, Properties: types.JSONStringMap{context.KubeNamespaceProperty: scopedNamespace}}, nil
		case openConnection:
			return &models.Connection{Name: "cluster", Type: models.ConnectionTypeKubernetes}, nil
		}
		return nil, nil
	})
	scope := func(connection, base string) ([]workload.Resource, error) {
		selector, err := kubernetesTargetSelector(base, nil)
		Expect(err).ToNot(HaveOccurred())
		scoped, _, err := scopeToConnectionNamespace(ctx, connection, selector)
		if err != nil {
			return nil, err
		}
		return scoped.Filter(resources), nil
	}

	DescribeTable("reads the workloads of",
		func(connection, base string, want []string) {
			matched, err := scope(connection, base)
			Expect(err).ToNot(HaveOccurred())
			namespaces := []string{}
			for _, resource := range matched {
				namespaces = append(namespaces, resource.Namespace)
			}
			Expect(namespaces).To(ConsistOf(want))
		},
		Entry("its namespace when the query names none", scopedConnection, "kind=Deployment name=oipa", []string{scopedNamespace}),
		Entry("its namespace when the query names the same one", scopedConnection, "namespace=tenant-a name=oipa", []string{scopedNamespace}),
		Entry("every namespace through a connection that leaves it open", openConnection, "kind=Deployment name=oipa", []string{scopedNamespace, "tenant-b"}),
		Entry("every namespace through the ambient cluster", "", "kind=Deployment name=oipa", []string{scopedNamespace, "tenant-b"}),
	)

	It("refuses a query pinning another namespace than the connection's", func() {
		_, err := scope(scopedConnection, "namespace=tenant-b name=oipa")
		Expect(err).To(MatchError(And(ContainSubstring(`"tenant-b"`), ContainSubstring(`scoped to namespace "tenant-a"`))))
	})

	DescribeTable("offers only its namespace to the namespace filter",
		func(base, search string, want []query.FilterOption) {
			options, total, err := k8sLogsProvider{}.LookupFilterValues(ctx, query.ProviderRequest{Connection: scopedConnection, Query: base},
				query.FilterValueSearch{Binding: query.ColumnFilterBinding{Column: "namespace", Field: "namespace"}, Search: search})
			Expect(err).ToNot(HaveOccurred())
			Expect(options).To(Equal(want))
			Expect(total).To(Equal(&query.Total{Value: int64(len(want)), Exact: true}))
		},
		Entry("with no search", "", "", []query.FilterOption{{Value: scopedNamespace}}),
		Entry("with a search it matches", "", "ant-a", []query.FilterOption{{Value: scopedNamespace}}),
		Entry("with a search it does not match", "", "billing", []query.FilterOption{}),
		Entry("when the query pins the same namespace", "namespace=tenant-a", "", []query.FilterOption{{Value: scopedNamespace}}),
	)

	It("refuses namespace options for a query pinning another namespace", func() {
		options, total, err := k8sLogsProvider{}.LookupFilterValues(ctx,
			query.ProviderRequest{Connection: scopedConnection, Query: "namespace=tenant-b name=api"},
			query.FilterValueSearch{Binding: query.ColumnFilterBinding{Column: "namespace", Field: "namespace"}})
		Expect(err).To(MatchError(And(ContainSubstring(`"tenant-b"`), ContainSubstring(`scoped to namespace "tenant-a"`))))
		Expect(options).To(BeNil())
		Expect(total).To(BeNil())
	})
})
