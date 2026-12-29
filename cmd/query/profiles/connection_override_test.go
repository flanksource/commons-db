package profiles

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/profilestore"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("the per-run __connection override", func() {
	catalog := map[string]*models.Connection{
		"connection://opensearch/OS":           {Name: "OS", Namespace: "opensearch", Type: models.ConnectionTypeOpenSearch},
		"connection://OS":                      {Name: "OS", Namespace: "opensearch", Type: models.ConnectionTypeOpenSearch},
		"connection://es":                      {Name: "es", Type: models.ConnectionTypeElasticSearch},
		"connection://gavel":                   {Name: "gavel", Type: models.ConnectionTypePostgres},
		"connection://traces":                  {Name: "traces", Type: models.ConnectionTypeOpenTelemetry},
		"3f2b1c9e-0000-4000-8000-000000000001": {Name: "by-id", Type: models.ConnectionTypeOpenSearch},
	}
	ctx := dbcontext.New().WithConnectionResolver(func(_ dbcontext.Context, reference string) (*models.Connection, error) {
		return catalog[reference], nil
	})
	logs := query.Profile{
		Name:     "Logs",
		Provider: query.ProviderConfig{Type: "opensearch", Connection: "connection://stored"},
	}

	It("replaces the stored connection with the chosen one", func() {
		got, err := OverrideConnection(ctx, logs, "connection://es")
		Expect(err).NotTo(HaveOccurred())
		Expect(got.Provider.Connection).To(Equal("connection://es"))
		Expect(logs.Provider.Connection).To(Equal("connection://stored"), "the stored profile is not mutated")
	})

	It("accepts a bare name for a namespaced connection, as a profile may", func() {
		got, err := OverrideConnection(ctx, logs, "connection://OS")
		Expect(err).NotTo(HaveOccurred())
		Expect(got.Provider.Connection).To(Equal("connection://OS"))
	})

	It("accepts a connection id", func() {
		got, err := OverrideConnection(ctx, logs, "3f2b1c9e-0000-4000-8000-000000000001")
		Expect(err).NotTo(HaveOccurred())
		Expect(got.Provider.Connection).To(Equal("3f2b1c9e-0000-4000-8000-000000000001"))
	})

	DescribeTable("rejects a connection that cannot serve the profile, saying why",
		func(reference string, status int, code string, message string) {
			_, err := OverrideConnection(ctx, logs, reference)
			var rejected *ConnectionOverrideError
			Expect(err).To(BeAssignableToTypeOf(rejected))
			rejected = err.(*ConnectionOverrideError)
			Expect(rejected.Status).To(Equal(status))
			Expect(rejected.Code).To(Equal(code))
			Expect(rejected.Error()).To(ContainSubstring(message))
		},
		Entry("a connection of an incompatible type", "connection://gavel", http.StatusBadRequest,
			"connection_type_mismatch", `has type "postgres"; provider "opensearch" needs one of [opensearch elasticsearch]`),
		Entry("a connection that does not exist", "connection://gone", http.StatusNotFound,
			"connection_not_found", `connection "connection://gone" not found`),
		Entry("an inline DSN rather than a stored connection", "postgres://u:p@db/app", http.StatusBadRequest,
			"invalid_connection", "must be a connection://<namespace>/<name> reference or a connection id"),
		Entry("a blank reference", "  ", http.StatusBadRequest,
			"invalid_connection", "must not be blank"),
	)

	It("rejects a provider that takes no stored connection", func() {
		_, err := OverrideConnection(ctx, query.Profile{Name: "x", Provider: query.ProviderConfig{Type: "no-such-provider"}}, "connection://es")
		Expect(err).To(MatchError(ContainSubstring(`provider "no-such-provider" does not take a connection override: there is no provider of that name, nor a datasource-no-such-provider plugin`)))
		Expect(err.(*ConnectionOverrideError).Code).To(Equal("connection_override_unsupported"))
	})

	Describe("over HTTP", func() {
		serve := func(rawQuery string) *httptest.ResponseRecorder {
			store, err := NewFileStore(GinkgoT().TempDir())
			Expect(err).NotTo(HaveOccurred())
			Expect(store.Save(context.Background(), logs)).To(Succeed())
			handler := newExecHandler("/api/v1", ctx, store, &nextMarker{})
			request := httptest.NewRequest(http.MethodGet, "/api/v1/profile/Logs?"+rawQuery, nil)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			return response
		}

		It("answers an incompatible connection with a 400 that names the problem", func() {
			response := serve("__connection=" + url.QueryEscape("connection://gavel"))
			Expect(response.Code).To(Equal(http.StatusBadRequest))
			Expect(response.Body.String()).To(ContainSubstring("connection_type_mismatch"))
		})

		It("answers an unknown connection with a 404 that names the problem", func() {
			response := serve("__connection=" + url.QueryEscape("connection://gone"))
			Expect(response.Code).To(Equal(http.StatusNotFound))
			Expect(response.Body.String()).To(ContainSubstring("connection_not_found"))
		})

		It("does not hand the override to the profile as a template param", func() {
			Expect(IsReservedParam("__connection")).To(BeTrue())
		})
	})

	// `profiles run` and the `query <profile>` CLI read through Run, so a profile
	// that leaves its connection to the caller needs --connection there too.
	Describe("on a run", func() {
		spans := query.Profile{Name: "spans", Provider: query.ProviderConfig{Type: "opentelemetry"}}

		run := func(options RunFlags) error {
			store, err := NewFileStore(GinkgoT().TempDir())
			Expect(err).NotTo(HaveOccurred())
			Expect(store.Save(context.Background(), spans)).To(Succeed())
			service, err := New(Options{
				Store:      func() (profilestore.Store, error) { return store, nil },
				Context:    func() dbcontext.Context { return ctx },
				DecodeBody: func(_ context.Context, body map[string]any) (map[string]any, error) { return body, nil },
			})
			Expect(err).NotTo(HaveOccurred())
			_, err = service.Run(context.Background(), spans.Name, options)
			return err
		}

		It("asks for --connection when the profile names none", func() {
			Expect(run(RunFlags{})).To(MatchError(
				`profile "spans" names no opentelemetry connection; pass --connection connection://<namespace>/<name> or a connection id`))
		})

		It("validates the chosen connection as the HTTP override does", func() {
			err := run(RunFlags{Connection: "connection://gavel"})
			Expect(err).To(BeAssignableToTypeOf(&ConnectionOverrideError{}))
			Expect(err.(*ConnectionOverrideError).Code).To(Equal("connection_type_mismatch"))
		})
	})

	// The opentelemetry provider reads spans straight from an OpenSearch or
	// Elasticsearch connection, or from the one an opentelemetry connection nests.
	Describe("for an opentelemetry profile", func() {
		spans := query.Profile{Name: "spans", Provider: query.ProviderConfig{Type: "opentelemetry"}}

		DescribeTable("takes the connections its provider reads spans from",
			func(reference string) {
				got, err := OverrideConnection(ctx, spans, reference)
				Expect(err).NotTo(HaveOccurred())
				Expect(got.Provider.Connection).To(Equal(reference))
			},
			Entry("an opentelemetry connection", "connection://traces"),
			Entry("an OpenSearch connection holding the spans itself", "connection://opensearch/OS"),
			Entry("an Elasticsearch connection holding the spans itself", "connection://es"),
		)

		It("refuses a connection that holds no spans", func() {
			_, err := OverrideConnection(ctx, spans, "connection://gavel")
			Expect(err).To(MatchError(ContainSubstring(
				`has type "postgres"; provider "opentelemetry" needs one of [opentelemetry opensearch elasticsearch]`)))
		})
	})
})
