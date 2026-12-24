package context

import (
	"context"
	"maps"
	"strings"
	"time"

	"github.com/flanksource/commons-db/models"
	commons "github.com/flanksource/commons/context"
	"github.com/google/uuid"
	"github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

var _ = ginkgo.Describe("Connection Tests", func() {
	ginkgo.Describe("cache identity", func() {
		ginkgo.It("changes with the stored connection version and resolver scope", func() {
			updatedAt := time.Date(2026, time.August, 22, 10, 0, 0, 0, time.UTC)
			connection := &models.Connection{ID: uuid.New(), Name: "analytics", UpdatedAt: updatedAt}
			resolverFactory := func() ConnectionResolver {
				return func(Context, string) (*models.Connection, error) { return connection, nil }
			}
			first := NewContext(context.Background()).WithConnectionResolver(resolverFactory())

			original, err := first.ConnectionCacheIdentity("connection://analytics")
			Expect(err).NotTo(HaveOccurred())
			connection.UpdatedAt = updatedAt.Add(time.Hour)
			changed, err := first.ConnectionCacheIdentity("connection://analytics")
			Expect(err).NotTo(HaveOccurred())
			Expect(changed).NotTo(Equal(original))

			second := NewContext(context.Background()).WithConnectionResolver(resolverFactory())
			otherScope, err := second.ConnectionCacheIdentity("connection://analytics")
			Expect(err).NotTo(HaveOccurred())
			Expect(otherScope).NotTo(Equal(changed))

			wrapped := first.Wrap(context.Background())
			wrappedIdentity, err := wrapped.ConnectionCacheIdentity("connection://analytics")
			Expect(err).NotTo(HaveOccurred())
			Expect(wrappedIdentity).To(Equal(changed))
		})

		ginkgo.It("changes when the connection an opentelemetry one names is edited", func() {
			wrapper := &models.Connection{ID: uuid.New(), Name: "spans", Type: models.ConnectionTypeOpenTelemetry, Properties: map[string]string{"connection": "connection://search"}}
			search := &models.Connection{ID: uuid.New(), Name: "search", Type: models.ConnectionTypeOpenSearch, URL: "https://one.example.com"}
			ctx := NewContext(context.Background()).WithConnectionResolver(func(_ Context, reference string) (*models.Connection, error) {
				return map[string]*models.Connection{"connection://spans": wrapper, "connection://search": search}[reference], nil
			})
			original, err := ctx.ConnectionCacheIdentity("connection://spans")
			Expect(err).NotTo(HaveOccurred())
			search.URL = "https://two.example.com"
			Expect(ctx.ConnectionCacheIdentity("connection://spans")).NotTo(Equal(original))
		})

		ginkgo.DescribeTable("follows an opentelemetry connection to what its reference resolves to", func(property, secret string) {
			envCache.Flush()
			search := &models.Connection{ID: uuid.New(), Name: "search", Type: models.ConnectionTypeOpenSearch, URL: "https://one.example.com"}
			ctx := cacheTestContext("https://cluster", "principal", secret, "").WithConnectionResolver(func(_ Context, reference string) (*models.Connection, error) {
				return map[string]*models.Connection{
					"connection://spans": {
						Name: "spans", Namespace: "prod", Type: models.ConnectionTypeOpenTelemetry, Properties: map[string]string{"connection": property},
					},
					"connection://search": search,
				}[reference], nil
			})
			original, err := ctx.ConnectionCacheIdentity("connection://spans")
			Expect(err).NotTo(HaveOccurred())
			search.URL = "https://two.example.com"
			Expect(ctx.ConnectionCacheIdentity("connection://spans")).NotTo(Equal(original))
		},
			ginkgo.Entry("a secret", "secret://database/password", " connection://search\n"),
			ginkgo.Entry("a bare name", "search", ""),
		)

		ginkgo.DescribeTable("changes when a secret the named connection's address is held in rotates", func(backend models.Connection) {
			envCache.Flush()
			backend.ID, backend.Name, backend.Namespace, backend.Type = uuid.New(), "search", "prod", models.ConnectionTypeOpenSearch
			stored := backend
			stored.Properties = maps.Clone(backend.Properties)
			ctx := cacheTestContext("https://cluster", "principal", "https://one.example.com", "").WithConnectionResolver(func(_ Context, reference string) (*models.Connection, error) {
				return map[string]*models.Connection{
					"connection://spans":  {Name: "spans", Type: models.ConnectionTypeOpenTelemetry, Properties: map[string]string{"connection": "connection://search"}},
					"connection://search": &backend,
				}[reference], nil
			})
			original, err := ctx.ConnectionCacheIdentity("connection://spans")
			Expect(err).NotTo(HaveOccurred())
			Expect(original).NotTo(ContainSubstring("example.com"))
			Expect(ctx.ConnectionCacheIdentity("connection://spans")).To(Equal(original))

			client, err := ctx.LocalKubernetes()
			Expect(err).NotTo(HaveOccurred())
			secret, err := client.CoreV1().Secrets("prod").Get(ctx, "database", metav1.GetOptions{})
			Expect(err).NotTo(HaveOccurred())
			secret.Data["password"] = []byte("https://two.example.com")
			_, err = client.CoreV1().Secrets("prod").Update(ctx, secret, metav1.UpdateOptions{})
			Expect(err).NotTo(HaveOccurred())
			Expect(InvalidateSecretCache(ctx, "prod", "database", "password")).To(Succeed())

			Expect(ctx.ConnectionCacheIdentity("connection://spans")).NotTo(Equal(original))
			Expect(backend).To(Equal(stored), "the stored connection keeps its references")
		},
			ginkgo.Entry("in its URL", models.Connection{URL: "secret://database/password"}),
			ginkgo.Entry("in its username", models.Connection{Username: "secret://database/password"}),
			ginkgo.Entry("in a property", models.Connection{URL: "$(properties.host)", Properties: map[string]string{"host": "secret://database/password"}}),
		)

		ginkgo.It("tells apart the inline URLsan opentelemetry connection names, without retaining them", func() {
			identity := func(nested string) string {
				ctx := NewContext(context.Background()).WithConnectionResolver(func(Context, string) (*models.Connection, error) {
					return &models.Connection{Name: "spans", Type: models.ConnectionTypeOpenTelemetry, Properties: map[string]string{"connection": nested}}, nil
				}).WithConnectionCacheScope("test")
				identity, err := ctx.ConnectionCacheIdentity("connection://spans")
				Expect(err).NotTo(HaveOccurred())
				return identity
			}
			one := identity("opensearch://user:sensitive@one.example.com")
			Expect(one).NotTo(ContainSubstring("sensitive"))
			Expect(identity("opensearch://user:sensitive@one.example.com")).To(Equal(one))
			Expect(identity("opensearch://user:sensitive@two.example.com")).NotTo(Equal(one))
		})

		ginkgo.It("hashes inline credentials instead of retaining them in the key", func() {
			identity, err := NewContext(context.Background()).ConnectionCacheIdentity(
				"postgres://user:sensitive-password@example.invalid/app",
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(identity).To(HavePrefix("unscoped:namespace::inline:"))
			Expect(strings.Contains(identity, "sensitive-password")).To(BeFalse())
		})
	})

	ginkgo.It("resolves a virtual connection before consulting the database", func() {
		virtual := &models.Connection{Name: "snapshot", Namespace: "reconciliations", Type: models.ConnectionTypeSQLite}
		ctx := NewContext(context.Background()).WithConnectionResolver(func(_ Context, reference string) (*models.Connection, error) {
			if reference == "connection://reconciliations/snapshot" {
				return virtual, nil
			}
			return nil, nil
		})
		resolved, err := FindConnectionByURL(ctx, "connection://reconciliations/snapshot")
		Expect(err).NotTo(HaveOccurred())
		Expect(resolved).To(Equal(virtual))
	})

	ginkgo.Describe("GetConnectionNameType", func() {
		testCases := []struct {
			name       string
			connection string
			Expect     struct {
				name      string
				namespace string
				found     bool
			}
		}{
			{
				name:       "valid connection string",
				connection: "connection://default/mission_control",
				Expect: struct {
					name      string
					namespace string
					found     bool
				}{
					name:      "mission_control",
					namespace: "default",
					found:     true,
				},
			},
			{
				name:       "empty namespace",
				connection: "connection://  /mission_control",
				Expect: struct {
					name      string
					namespace string
					found     bool
				}{
					name:      "mission_control",
					namespace: "",
					found:     true,
				},
			},
			{
				name:       "invalid connection string",
				connection: "invalid-connection-string",
				Expect: struct {
					name      string
					namespace string
					found     bool
				}{
					name:      "",
					namespace: "",
					found:     false,
				},
			},
			{
				name:       "empty connection string",
				connection: "",
				Expect: struct {
					name      string
					namespace string
					found     bool
				}{
					name:      "",
					namespace: "",
					found:     false,
				},
			},
			{
				name:       "namespace only",
				connection: "connection://default/",
				Expect: struct {
					name      string
					namespace string
					found     bool
				}{
					name:      "",
					namespace: "default",
					found:     false,
				},
			},
		}

		for _, tc := range testCases {
			tc := tc // capture range variable
			ginkgo.Context(tc.name, func() {
				ginkgo.It("should return the correct name, namespace, and found status", func() {
					name, namespace, found := extractConnectionNameType(tc.connection)
					Expect(name).To(Equal(tc.Expect.name))
					Expect(namespace).To(Equal(tc.Expect.namespace))
					Expect(found).To(Equal(tc.Expect.found))
				})
			})
		}
	})

	ginkgo.Describe("HydrateConnection", func() {
		dummyContext := Context{
			Context: commons.NewContext(context.Background()),
		}

		testCases := []struct {
			name       string
			connection models.Connection
			expect     string
		}{
			{
				name: "properties templating",
				connection: models.Connection{
					URL:      "postgres://$(username):$(password)@$(properties.host):$(properties.port)/$(properties.database)",
					Username: "the-username",
					Password: "the-password",
					Properties: map[string]string{
						"host":     "localhost",
						"database": "mission_control",
						"port":     "5443",
					},
				},
				expect: "postgres://the-username:the-password@localhost:5443/mission_control",
			},
			{
				name: "space and newline trimming",
				connection: models.Connection{
					URL: `

                        postgres://$(username):$(password)@$(properties.host):$(properties.port)/$(properties.database)

                    `,
					Username: "  the-username",
					Password: "the-password  ",
					Properties: map[string]string{
						"host":     "localhost",
						"database": "mission_control",
						"port":     "5443",
					},
				},
				expect: "postgres://the-username:the-password@localhost:5443/mission_control",
			},
		}

		for _, tc := range testCases {
			tc := tc // capture range variable
			ginkgo.Context(tc.name, func() {
				ginkgo.It("should return the correct hydrated URL", func() {
					resp, err := HydrateConnection(dummyContext, &tc.connection)
					Expect(err).ToNot(HaveOccurred())
					Expect(resp.URL).To(Equal(tc.expect))
				})
			})
		}
	})
})
