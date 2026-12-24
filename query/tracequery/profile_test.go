package tracequery

import (
	"context"
	"net/http/httptest"
	"time"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/esdsl"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("trace search of a profile with a host-set filter", func() {
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
	var index *jaegerIndex
	var profile query.Profile
	var service Service

	BeforeEach(func() {
		index = &jaegerIndex{mapping: mappingOf(nestedTags), docs: []map[string]any{
			jaegerSpan("trace-own", "own-root", "", "env-a-oipa", at, "plan", "X"),
			jaegerSpan("trace-own", "own-api", "own-root", "shared-api", at),
			jaegerSpan("trace-other", "other-root", "", "env-b-oipa", at, "plan", "X"),
		}}
		server := httptest.NewServer(index)
		DeferCleanup(server.Close)
		profile = query.Profile{
			Name:     "environment traces",
			Provider: query.ProviderConfig{Type: "opentelemetry", Options: map[string]any{"index": "traces-*", "format": "jaeger"}},
			Params: []query.ParamDef{
				{Name: "from", Type: query.ParamTypeDateTime, Role: query.ParamRoleTimeFrom, Default: "now-1s"},
				{Name: "services", Type: query.ParamTypeList, Field: "service", Hidden: true, Required: true, Default: "{{ environment.services }}"},
			},
		}
		service = Service{Profile: func(ctx context.Context, _ Request) (dbcontext.Context, query.Profile, error) {
			return dbcontext.NewContext(ctx).
				WithTemplateValues(func(dbcontext.Context) (map[string]any, error) {
					return map[string]any{"environment": map[string]any{"services": "env-a-oipa,env-a-cycle"}}, nil
				}).
				WithConnectionDefaults(func(dbcontext.Context, string) (string, error) { return "connection://search", nil }).
				WithConnectionResolver(func(dbcontext.Context, string) (*models.Connection, error) {
					return &models.Connection{Name: "search", Type: models.ConnectionTypeOpenSearch, URL: server.URL}, nil
				}), profile, nil
		}}
	})

	It("finds only its traces, whole, and facets only its services", func() {
		result, err := service.Search(context.Background(), Request{Source: "environment", Attributes: Modes{"plan=X": Include}})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Traces).To(HaveExactElements(And(HaveField("TraceID", "trace-own"), HaveField("SpanCount", 2))))
		Expect(readTraces(index)).To(HaveExactElements("trace-own"))
	})

	It("finds nothing for a service the filter leaves out", func() {
		result, err := service.Search(context.Background(), Request{Source: "environment", Services: Modes{"env-b-oipa": Include}})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Traces).To(BeEmpty())
		Expect(index.reads).To(BeEmpty())
	})

	It("holds every group of filters, and what they offer, to its own spans", func() {
		result, err := service.Search(context.Background(), Request{Source: "environment", Services: Modes{"env-a-oipa": Include}, And: []SpanFilter{{Services: Modes{"shared-api": Include}}}})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Traces).To(BeEmpty(), "shared-api is not one of the environment's services")
		offered, err := service.Lookup(context.Background(), Request{Source: "environment"}, Lookup{Filter: "services"})
		Expect(err).NotTo(HaveOccurred())
		Expect(offered.Filters["services"].Counts).To(Equal(map[string]int{"env-a-oipa": 1}))
	})

	It("never offers one environment the values found for another", func() {
		// One context, so that both read through the same connection and cache.
		shared, profile, err := service.Profile(context.Background(), Request{})
		Expect(err).NotTo(HaveOccurred())
		offers := func(environment string) {
			GinkgoHelper()
			of := Service{Profile: func(context.Context, Request) (dbcontext.Context, query.Profile, error) {
				return shared.WithTemplateValues(func(dbcontext.Context) (map[string]any, error) {
					return map[string]any{"environment": map[string]any{"services": environment}}, nil
				}), profile, nil
			}}
			offered, err := of.Lookup(context.Background(), Request{Source: "environment"}, Lookup{Filter: "services"})
			Expect(err).NotTo(HaveOccurred())
			Expect(offered.Filters["services"].Counts).To(Equal(map[string]int{environment: 1}))
		}
		offers("env-a-oipa")
		asked := len(index.queries)
		offers("env-a-oipa")
		Expect(index.queries).To(HaveLen(asked), "a repeated lookup answers from the cache")
		offers("env-b-oipa")
		Expect(len(index.queries)).To(BeNumerically(">", asked))
	})

	It("opens a trace with a span of its own, and no other", func() {
		detail, err := service.Trace(context.Background(), Request{Source: "environment"}, "trace-own")
		Expect(err).NotTo(HaveOccurred())
		Expect(detail.Spans).To(HaveLen(2))
		_, err = service.Trace(context.Background(), Request{Source: "environment"}, "trace-other")
		Expect(err).To(MatchError(ErrTraceNotFound))
		Expect(index.reads).To(HaveLen(1))
	})

	It("applies the profile's own search", func() {
		profile.Search = &esdsl.Search{Query: &esdsl.Condition{Op: esdsl.OpTerm, Field: "attributes.plan", Value: esdsl.Literal("Y")}}
		result, err := service.Search(context.Background(), Request{Source: "environment"})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Traces).To(BeEmpty())
	})

	DescribeTable("refuses a profile whose filters it cannot apply", func(change func(), message string) {
		change()
		_, err := service.Search(context.Background(), Request{Source: "environment"})
		Expect(err).To(MatchError(ContainSubstring(message)))
	},
		Entry("a provider search", func() { profile.Provider.Options["search"] = map[string]any{"query": map[string]any{}} }, "provider.options.search"),
		Entry("a query", func() { profile.Query = "status:error" }, "not in query"),
		Entry("another provider", func() { profile.Provider.Type = "opensearch" }, "holds no spans"),
	)
})
