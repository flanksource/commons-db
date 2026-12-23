package profiles

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"

	"github.com/flanksource/clicky/rpc"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/profilestore"
)

var _ = Describe("traces of a span profile", func() {
	spans := query.Profile{
		Name: "env.traces", Render: query.RenderTraces,
		Provider: query.ProviderConfig{Type: "opentelemetry", Connection: "connection://traces"},
	}
	var hook profilestore.BeforeExecuteFunc
	get := func(path string) *httptest.ResponseRecorder {
		store, err := NewFileStore(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		Expect(store.Save(context.Background(), spans)).To(Succeed())
		service, err := New(Options{
			Store:         func() (profilestore.Store, error) { return store, nil },
			Context:       func() dbcontext.Context { return dbcontext.New() },
			DecodeBody:    DecodeRequestBody,
			BeforeExecute: hook,
		})
		Expect(err).NotTo(HaveOccurred())
		handler, err := service.Handler("/api/v1", &nextMarker{})
		Expect(err).NotTo(HaveOccurred())
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		return response
	}
	BeforeEach(func() { hook = nil })

	DescribeTable("refuses", func(path string, status int, message string) {
		response := get(path)
		Expect(response.Code).To(Equal(status), response.Body.String())
		Expect(response.Body.String()).To(ContainSubstring(message))
	},
		Entry("an index other than the profile's", "/api/v1/profile/profile-env-traces/traces?index=other-*", http.StatusBadRequest, "names its own index"),
		Entry("a parameter no trace search has", "/api/v1/profile/profile-env-traces/traces?services_enforced=x", http.StatusBadRequest, "services_enforced"),
		Entry("a profile that does not exist", "/api/v1/profile/profile-missing/traces", http.StatusNotFound, "profile_not_found"),
	)

	It("asks the host's hook before a trace is opened", func() {
		hook = func(_ context.Context, reads []profilestore.ReadRequest) (func(), error) {
			return nil, fmt.Errorf("%w: %s", profilestore.ErrProfileForbidden, reads[0].Profile.Name)
		}
		Expect(get("/api/v1/profile/profile-env-traces/traces/abc").Code).To(Equal(http.StatusForbidden))
	})

	It("documents the routes of a profile whose traces can be searched", func() {
		paths := func(profile query.Profile) map[string]rpc.OpenAPIPath {
			spec := &rpc.OpenAPISpec{Paths: map[string]rpc.OpenAPIPath{}}
			addProfileTraces(spec, profile, "/api/v1/profile/profile-env-traces")
			return spec.Paths
		}
		Expect(paths(spans)).To(And(HaveKey("/api/v1/profile/profile-env-traces/traces"), HaveKey("/api/v1/profile/profile-env-traces/traces/{traceId}")))
		authored := spans
		authored.Provider.Options = map[string]any{"search": map[string]any{}}
		Expect(paths(authored)).To(BeEmpty(), "its filters are where a trace search cannot apply them")
	})
})
