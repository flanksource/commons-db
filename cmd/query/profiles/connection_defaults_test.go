package profiles

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/profilestore"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/pflag"
)

type connectionRecordingProvider struct {
	connection string
}

func (*connectionRecordingProvider) Type() string { return "opentelemetry" }

func (p *connectionRecordingProvider) Execute(_ dbcontext.Context, req query.ProviderRequest) ([]query.Row, error) {
	p.connection = req.Connection
	return []query.Row{{"source": req.Connection}}, nil
}

var _ = Describe("profile default connection selection", func() {
	const reference = "connection://tenant-a/traces"
	var (
		provider *connectionRecordingProvider
		profile  query.Profile
		store    *FileStore
	)

	BeforeEach(func() {
		provider = &connectionRecordingProvider{}
		original, err := query.GetProvider(provider.Type())
		Expect(err).NotTo(HaveOccurred())
		query.RegisterProvider(provider)
		DeferCleanup(query.RegisterProvider, original)

		profile = query.Profile{Name: "spans", Provider: query.ProviderConfig{Type: provider.Type()}}
		store, err = NewFileStore(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		Expect(store.Save(context.Background(), profile)).To(Succeed())
	})

	DescribeTable("selects a connection for the CLI run", func(args []string, defaultError error, wantDefaultCalls int) {
		defaultCalls := 0
		ctx := dbcontext.New().WithConnectionDefaults(func(dbcontext.Context, string) (string, error) {
			defaultCalls++
			return reference, defaultError
		}).WithConnectionResolver(func(_ dbcontext.Context, name string) (*models.Connection, error) {
			Expect(name).To(Equal(reference))
			return &models.Connection{Name: "traces", Namespace: "tenant-a", Type: models.ConnectionTypeOpenTelemetry}, nil
		})
		service, err := New(Options{
			Store:      func() (profilestore.Store, error) { return store, nil },
			Context:    func() dbcontext.Context { return ctx },
			DecodeBody: func(_ context.Context, body map[string]any) (map[string]any, error) { return body, nil },
		})
		Expect(err).NotTo(HaveOccurred())
		command, err := service.profileCommand(profile, profile.Name, pflag.NewFlagSet("", pflag.ContinueOnError))
		Expect(err).NotTo(HaveOccurred())
		command.SetArgs(args)

		Expect(command.Execute()).To(Succeed())
		Expect(provider.connection).To(Equal(reference))
		Expect(defaultCalls).To(Equal(wantDefaultCalls))
	},
		Entry("from the explicit flag even when lookup would fail", []string{"--connection", reference}, errors.New("defaults unavailable"), 0),
		Entry("from a single default lookup when the flag is absent", []string{}, nil, 1),
	)

	It("uses the request's HTTP default exactly once", func() {
		type requestConnectionKey struct{}
		defaultCalls := 0
		ctx := dbcontext.New().WithConnectionDefaults(func(ctx dbcontext.Context, providerType string) (string, error) {
			Expect(providerType).To(Equal(provider.Type()))
			defaultCalls++
			if connection, ok := ctx.Value(requestConnectionKey{}).(string); ok {
				return connection, nil
			}
			return "connection://server/traces", nil
		})
		handler := newExecHandler("/api/v1", ctx, store, &nextMarker{})
		request := httptest.NewRequest(http.MethodGet, "/api/v1/profile/spans", nil)
		request = request.WithContext(context.WithValue(request.Context(), requestConnectionKey{}, reference))
		response := httptest.NewRecorder()

		handler.ServeHTTP(response, request)

		Expect(response.Code).To(Equal(http.StatusOK), response.Body.String())
		Expect(provider.connection).To(Equal(reference))
		Expect(defaultCalls).To(Equal(1))
		stored, err := store.Get(request.Context(), profile.Name)
		Expect(err).NotTo(HaveOccurred())
		Expect(stored.Provider.Connection).To(BeEmpty())
	})
})
