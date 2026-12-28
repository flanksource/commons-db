package connection_test

import (
	gocontext "context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"

	"github.com/flanksource/commons/har"
	"github.com/flanksource/commons/logger"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"sigs.k8s.io/yaml"

	"github.com/flanksource/commons-db/connection"
	"github.com/flanksource/commons-db/connection/crd"
	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/observability"
	"github.com/flanksource/commons-db/types"
)

// metadataHAR observes the headers of a client's requests.
type metadataHAR struct {
	gocontext.Context
	collector *har.Collector
}

func (c metadataHAR) HARCollector() *har.Collector { return c.collector }
func (c metadataHAR) EffectiveHARCollector(string, *har.Collector) *har.Collector {
	return c.collector
}
func (c metadataHAR) EffectiveHARLevel(string) (logger.LogLevel, string) { return logger.Debug, "test" }
func (c metadataHAR) HTTPLoggingContent(string) (bool, bool)             { return true, false }

var _ = Describe("the headers of an HTTP connection", func() {
	var (
		server *httptest.Server
		got    []http.Header
		ctx    dbcontext.Context
	)

	BeforeEach(func() {
		got = nil
		server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got = append(got, r.Header)
			if to := r.URL.Query().Get("to"); to != "" {
				http.Redirect(w, r, to, http.StatusTemporaryRedirect)
			}
		}))
		DeferCleanup(server.Close)
		ctx = dbcontext.New().WithConnectionResolver(func(_ dbcontext.Context, reference string) (*models.Connection, error) {
			if reference != "connection://telltale-vault/billing" {
				return nil, nil
			}
			return &models.Connection{Type: "telltale-vault", Password: "$(hunter2)\n"}, nil
		})
	})

	// stored is the connection of a resource whose spec.http has the server's
	// address and spec.
	stored := func(spec string) (connection.HTTPConnection, error) {
		GinkgoHelper()
		var resource crd.Connection
		Expect(yaml.UnmarshalStrict([]byte("metadata: {name: billing, namespace: prod}\nspec:\n  http: {url: '"+server.URL+"/v1', "+spec+"}"), &resource)).To(Succeed())
		model, err := crd.ToModel(&resource)
		Expect(err).NotTo(HaveOccurred())
		hydrated, err := dbcontext.HydrateConnection(ctx, &model)
		Expect(err).NotTo(HaveOccurred())
		return connection.NewHTTPConnection(ctx, *hydrated)
	}
	const fromVault = "headers: [{name: x-billing-key, valueFrom: {connection: 'connection://telltale-vault/billing'}}, {name: X-Tenant, value: acme}]"

	// clients are the two ways to send requests as a connection, with everything
	// that can watch them.
	clients := map[string]func(connection.HTTPConnection, metadataHAR, string) error{
		"Transport": func(conn connection.HTTPConnection, watch metadataHAR, address string) error {
			client := &http.Client{Transport: observability.ApplyHTTPObservability(watch, "http", conn.Transport(), nil)}
			response, err := client.Get(address)
			if err == nil {
				Expect(response.Request.Header).NotTo(HaveKey("X-Billing-Key"))
				Expect(response.Body.Close()).To(Succeed())
			}
			return err
		},
		"CreateHTTPClient": func(conn connection.HTTPConnection, watch metadataHAR, address string) error {
			client, err := connection.CreateHTTPClient(ctx, conn)
			if err != nil {
				return err
			}
			observability.ApplyHTTPClientObservability(watch, "http", client, nil)
			response, err := client.R(ctx).Get(address)
			if err == nil {
				Expect(response.Body.Close()).To(Succeed())
			}
			return err
		},
	}
	for name, send := range clients {
		Describe("through "+name, func() {
			It("have the values of their references, and are in no log", func() {
				conn, err := stored(fromVault + ", bearer: {value: a-token}")
				Expect(err).NotTo(HaveOccurred())
				watch := metadataHAR{Context: ctx, collector: har.NewCollector(har.DefaultConfig())}
				Expect(send(conn, watch, server.URL+"/v1/invoices")).To(Succeed())
				Expect(got).To(HaveExactElements(And(HaveKeyWithValue("X-Billing-Key", []string{"$(hunter2)"}), HaveKeyWithValue("X-Tenant", []string{"acme"}),
					HaveKeyWithValue("Authorization", []string{"Bearer a-token"}))))
				recorded, err := json.Marshal(watch.collector.Entries())
				Expect(err).NotTo(HaveOccurred())
				Expect(string(recorded)).To(And(ContainSubstring("/v1/invoices"), Not(ContainSubstring("hunter2")), Not(ContainSubstring("X-Tenant"))))
			})

			It("follow a redirect of the server, and go to no other", func() {
				var elsewhere []http.Header
				other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { elsewhere = append(elsewhere, r.Header) }))
				DeferCleanup(other.Close)
				conn, err := stored(fromVault)
				Expect(err).NotTo(HaveOccurred())
				watch := metadataHAR{Context: ctx, collector: har.NewCollector(har.DefaultConfig())}
				Expect(send(conn, watch, server.URL+"/v1?to=/v2")).To(Succeed())
				Expect(got).To(HaveExactElements(HaveKey("X-Billing-Key"), HaveKey("X-Billing-Key")))
				Expect(send(conn, watch, server.URL+"/v1?to="+url.QueryEscape(other.URL))).To(Succeed())
				Expect(send(conn, watch, other.URL)).To(Succeed())
				Expect(elsewhere).To(HaveExactElements(And(Not(HaveKey("X-Billing-Key")), Not(HaveKey("X-Tenant"))), Not(HaveKey("X-Billing-Key"))))
			})
		})
	}

	It("can be the only credential, also as Authorization", func() {
		conn, err := stored("headers: [{name: Authorization, value: Token hunter2}]")
		Expect(err).NotTo(HaveOccurred())
		Expect(conn.IsEmpty()).To(BeFalse())
		response, err := (&http.Client{Transport: conn.Transport()}).Get(server.URL)
		Expect(err).NotTo(HaveOccurred())
		Expect(response.Body.Close()).To(Succeed())
		Expect(got).To(HaveExactElements(HaveKeyWithValue("Authorization", []string{"Token hunter2"})))
	})

	DescribeTable("are refused", func(spec, expected string) {
		_, err := stored(spec)
		Expect(err).To(MatchError(And(ContainSubstring(expected), Not(ContainSubstring("hunter2")))))
	},
		Entry("with a bearer token that is Authorization too", "bearer: {value: a}, headers: [{name: authorization, value: hunter2}]", "sets Authorization both in its headers and with a bearer token"),
		Entry("with a password that is Authorization too", "username: {value: a}, password: {value: b}, headers: [{name: Authorization, value: hunter2}]", "with a username or password"),
		Entry("without a value", "headers: [{name: X-Key}]", "X-Key of the connection has no value"),
		Entry("without a name", "headers: [{value: hunter2}]", "header 1 of the connection has no name"),
		Entry("with a name that is not valid", "headers: [{name: 'X-Key: hunter2', value: a}]", "header 1 of the connection has no name"),
		Entry("with a line break", `headers: [{name: X-Key, value: "a\r\nX-Other: hunter2"}]`, "has a line break"),
		Entry("when the HTTP client decides them", "headers: [{name: host, value: hunter2}]", "cannot set the header Host"),
	)

	It("are never sent without an address to hold them to, nor before they are resolved", func() {
		reference := "connection://telltale-vault/billing"
		for expected, conn := range map[string]connection.HTTPConnection{
			"needs a url":  {Headers: []types.EnvVar{{Name: "X-Key", ValueStatic: "hunter2"}}},
			"has no value": {URL: server.URL, Headers: []types.EnvVar{{Name: "X-Key", ValueFrom: &types.EnvVarSource{Connection: &reference}}}},
		} {
			_, err := (&http.Client{Transport: conn.Transport()}).Get(server.URL)
			Expect(err).To(MatchError(And(ContainSubstring(expected), Not(ContainSubstring("hunter2")))))
			_, err = connection.CreateHTTPClient(ctx, conn)
			Expect(err).To(MatchError(ContainSubstring(expected)))
		}
		Expect(got).To(BeEmpty())
	})

	It("does not repeat a property that is no list", func() {
		_, err := dbcontext.HydrateConnection(ctx, &models.Connection{Name: "billing", Type: models.ConnectionTypeHTTP, Properties: types.JSONStringMap{"headers": `{"X-Key":"hunter2"}`}})
		Expect(err).To(MatchError(And(ContainSubstring("not a JSON list"), Not(ContainSubstring("hunter2")))))
		Expect(strings.Count(err.Error(), "billing")).To(Equal(1))
	})
})
