package connections

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/flanksource/clicky/cache"
	"github.com/flanksource/clicky/rpc"
	dbcontext "github.com/flanksource/commons-db/context"
	dbkubernetes "github.com/flanksource/commons-db/kubernetes"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons/logger"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
)

func workspaceConnection(connectionType, name, rawURL string, properties map[string]string) *models.Connection {
	namespace, short, namespaced := strings.Cut(name, "/")
	if !namespaced {
		namespace, short = "", name
	}
	return &models.Connection{
		ID: uuid.New(), Type: connectionType, Namespace: namespace, Name: short, URL: rawURL, Properties: properties,
	}
}

var _ = Describe("connection workspaces", func() {
	// grouped lists each workspace as "host: scope references".
	grouped := func(connections ...*models.Connection) []string {
		var lines []string
		for _, workspace := range buildWorkspaces(buildWorkspacesOptions{Connections: connections}) {
			references := make([]string, len(workspace.Scopes))
			for index, scope := range workspace.Scopes {
				references[index] = strings.TrimPrefix(scope.Reference, "connection://")
			}
			lines = append(lines, workspace.Host+": "+strings.Join(references, ", "))
		}
		return lines
	}
	search, sqlServer := models.ConnectionTypeOpenSearch, models.ConnectionTypeSQLServer

	DescribeTable("groups connections by what they reach",
		func(want []string, connections ...*models.Connection) {
			Expect(grouped(connections...)).To(Equal(want))
		},
		Entry("one cluster read as several environments", []string{"search.example.com: uat-a/logs, uat-b/logs"},
			workspaceConnection(search, "uat-a/logs", "https://search.example.com", nil),
			workspaceConnection(search, "uat-b/logs", "https://user:pw@SEARCH.example.com:443/", nil)),
		Entry("a templated host, a keyword string and a URL naming one server", []string{"db.example.com: a/sql, b/sql, c/sql"},
			workspaceConnection(sqlServer, "a/sql", "sqlserver://$(properties.host)", map[string]string{"host": "db.example.com"}),
			workspaceConnection(sqlServer, "b/sql", "server=db.example.com;user id=sa;password=x;database=B", nil),
			workspaceConnection(sqlServer, "c/sql", "sqlserver://db.example.com:1433?database=C", nil)),
		Entry("two ports on one host", []string{"db.example.com: a/sql", "db.example.com:31433: b/sql"},
			workspaceConnection(sqlServer, "a/sql", "sqlserver://db.example.com", nil),
			workspaceConnection(sqlServer, "b/sql", "sqlserver://db.example.com:31433", nil)),
		Entry("one host serving two kinds", []string{"example.com:9000: ch", "example.com:9000: os"},
			workspaceConnection(models.ConnectionTypeClickHouse, "ch", "https://example.com:9000", nil),
			workspaceConnection(search, "os", "https://example.com:9000", nil)),
		Entry("the same local port, which may be two tunnels", []string{"localhost:9200: a/os", "localhost:9200: b/os"},
			workspaceConnection(search, "a/os", "http://localhost:9200", nil),
			workspaceConnection(search, "b/os", "http://localhost:9200", nil)),
		Entry("the same workload, however it is reached, in one cluster only",
			[]string{"mssql.oipa: x/forwarded, y/service", "mssql.oipa: z/other-cluster"},
			workspaceConnection(sqlServer, "x/forwarded", "portforward://mssql.oipa:1433", map[string]string{"kubecontext": "beta"}),
			workspaceConnection(sqlServer, "y/service", "svc://mssql.oipa", map[string]string{"kubecontext": "beta"}),
			workspaceConnection(sqlServer, "z/other-cluster", "svc://mssql.oipa", map[string]string{"kubecontext": "lab"})),
		Entry("Kubernetes by context, never by name", []string{"gcloud: oipa/gcloud", "k3s: k3s, oipa/k3s"},
			workspaceConnection(models.ConnectionTypeKubernetes, "k3s", "", map[string]string{"kubecontext": "k3s"}),
			workspaceConnection(models.ConnectionTypeKubernetes, "oipa/k3s", "", map[string]string{"kubecontext": "k3s"}),
			workspaceConnection(models.ConnectionTypeKubernetes, "oipa/gcloud", "", nil)),
		Entry("an opentelemetry connection with the cluster it wraps", []string{"search.example.com: ns/os, spans"},
			workspaceConnection(search, "ns/os", "https://search.example.com", nil),
			workspaceConnection(models.ConnectionTypeOpenTelemetry, "spans", "connection://ns/os", nil)),
		Entry("an opentelemetry connection by the property a run reads, not its own endpoint", []string{"search.example.com: ns/os, spans"},
			workspaceConnection(search, "ns/os", "https://search.example.com", nil),
			workspaceConnection(models.ConnectionTypeOpenTelemetry, "spans", "https://otlp.example.com", map[string]string{"connection": "connection://ns/os"})),
		Entry("one context name in two kubeconfigs", []string{"default: a/k8s", "default: b/k8s"},
			workspaceConnection(models.ConnectionTypeKubernetes, "a/k8s", "", map[string]string{"kubecontext": "default", "kubeconfig": "/a"}),
			workspaceConnection(models.ConnectionTypeKubernetes, "b/k8s", "", map[string]string{"kubecontext": "default", "kubeconfig": "/b"})),
		Entry("two SQL Server instances on one host", []string{"db.example.com:14330: d/sql", `db.example.com\a: a/sql, c/sql`, `db.example.com\b: b/sql`},
			workspaceConnection(sqlServer, "a/sql", `server=db.example.com\A;database=x`, nil),
			workspaceConnection(sqlServer, "b/sql", `server=db.example.com\B;database=y`, nil),
			workspaceConnection(sqlServer, "c/sql", "sqlserver://db.example.com/a?database=z", nil),
			workspaceConnection(sqlServer, "d/sql", `server=db.example.com\A,14330`, nil)),
		Entry("a SQL Server whose quoted password reads like another server", []string{"db.example.com: a/sql"},
			workspaceConnection(sqlServer, "a/sql", `server=db.example.com;password="x;server=x\canary"`, nil)),
		Entry("a service and the pods of a name", []string{"db.prod: a/sql", "db.prod: b/sql, c/sql"},
			workspaceConnection(sqlServer, "a/sql", "portforward://db.prod:1433?kind=pod", nil),
			workspaceConnection(sqlServer, "b/sql", "portforward://db.prod:1433?kind=service", nil),
			workspaceConnection(sqlServer, "c/sql", "svc://db.prod", nil)),
		Entry("the pods one selector picks, in one namespace of one cluster", []string{
			"app=DB.prod: a/sql, b/sql", "app=db.prod: d/other-selector", "app=DB.prod: f/other-cluster", "app=DB.uat: e/other-namespace", "db.prod: c/named",
		},
			workspaceConnection(sqlServer, "a/sql", "portforward://.prod:1433?kind=pod&selector=app%3DDB", nil),
			workspaceConnection(sqlServer, "b/sql", "proxy://.prod?kind=pod&selector=app%3DDB", nil),
			workspaceConnection(sqlServer, "c/named", "portforward://db.prod?kind=pod", nil),
			workspaceConnection(sqlServer, "d/other-selector", "portforward://.prod?kind=pod&selector=app%3Ddb", nil),
			workspaceConnection(sqlServer, "e/other-namespace", "portforward://.uat?kind=pod&selector=app%3DDB", nil),
			workspaceConnection(sqlServer, "f/other-cluster", "portforward://.prod?kind=pod&selector=app%3DDB", map[string]string{"kubecontext": "lab"})),
		Entry("a selector in the connection's own namespace", []string{"app=db.prod: prod/a, prod/b"},
			workspaceConnection(sqlServer, "prod/a", "portforward://?selector=app%3Ddb", nil),
			workspaceConnection(sqlServer, "prod/b", "portforward://.prod?kind=service&selector=app%3Ddb", nil)),
		Entry("no address for a service without a name", []string{"a: x/a", "b: y/b"},
			workspaceConnection(sqlServer, "x/a", "svc://.prod?selector=app%3Ddb", nil),
			workspaceConnection(sqlServer, "y/b", "svc://.prod?selector=app%3Ddb", nil)),
		Entry("addresses held in secrets, each on its own", []string{"a-sql: a/a-sql", "b-sql: b/b-sql"},
			workspaceConnection(sqlServer, "a/a-sql", "sqlserver://$(properties.host)", map[string]string{"host": "secret://db/host"}),
			workspaceConnection(sqlServer, "b/b-sql", "secret://db/url", nil)),
		Entry("connections joined by hand, under a real host", []string{"db.example.com: a/hidden, b/sql"},
			workspaceConnection(sqlServer, "a/hidden", "secret://db/url", map[string]string{"workspace": "shared"}),
			workspaceConnection(sqlServer, "b/sql", "sqlserver://db.example.com", map[string]string{"workspace": "shared"})),
		Entry("nothing for a type with no workspace", nil,
			workspaceConnection(models.ConnectionTypeHTTP, "api", "https://example.com", nil)),
	)

	It("matches the connection an opentelemetry one names by id", func() {
		wrapped := workspaceConnection(search, "ns/os", "https://search.example.com", nil)
		spans := workspaceConnection(models.ConnectionTypeOpenTelemetry, "spans", "", map[string]string{"connection": wrapped.ID.String()})
		Expect(grouped(wrapped, spans)).To(Equal([]string{"search.example.com: ns/os, spans"}))
	})

	It("describes a workspace without a credential or a guessed stage", func() {
		connection := workspaceConnection(sqlServer, "uat-a/sql", "sqlserver://sa:hunter2@prod-db.example.com",
			map[string]string{"database": "OIPA_A"})
		workspaces := buildWorkspaces(buildWorkspacesOptions{Connections: []*models.Connection{connection}})
		Expect(workspaces).To(HaveLen(1))
		Expect(workspaces[0].ID).NotTo(BeEmpty())
		workspaces[0].ID = ""
		Expect(workspaces[0]).To(Equal(Workspace{
			Kind: "sql_server", Icon: "sqlserver", Host: "prod-db.example.com", Tools: []string{"query", "activity", "metrics", "history"}, Resolved: true,
			Scopes: []WorkspaceScope{{
				ConnectionID: connection.ID.String(), Reference: "connection://uat-a/sql", Label: "uat-a",
				Type: sqlServer, Database: "OIPA_A",
			}},
		}))
	})

	Describe("discovery over HTTP", func() {
		var (
			store     cache.Store
			secrets   *fake.Clientset
			detected  []string
			refreshed []bool
			detection func(*models.Connection) ([]string, error)
		)
		BeforeEach(func() {
			store, detected, refreshed = cache.NewMemory(), nil, nil
			secrets = fake.NewClientset(&corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "a"},
				Data:       map[string][]byte{"host": []byte("db.example.com"), "password": []byte("hunter2")},
			})
			detection = func(*models.Connection) ([]string, error) { return []string{"logs"}, nil }
		})
		serve := func(method, body string, connections ...*models.Connection) []Workspace {
			client := dbkubernetes.NewKubeClient(logger.GetLogger("test"), secrets, &rest.Config{Host: "https://" + uuid.NewString()})
			handler := newConnectionDashboardHandler(connectionDashboardHandlerOptions{
				Prefix: "/api/v1", Context: dbcontext.New().WithLocalKubernetes(client), Virtual: workspaceCatalog(connections),
				Cache: store, Next: http.NotFoundHandler(),
				DetectTools: func(_ context.Context, connection *models.Connection, refresh bool) ([]string, error) {
					refreshed = append(refreshed, refresh)
					detected = append(detected, connection.Name)
					return detection(connection)
				},
			})
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(method, connectionWorkspacesPath, strings.NewReader(body)))
			Expect(response.Code).To(Equal(http.StatusOK), response.Body.String())
			var listed workspacesResponse
			Expect(json.Unmarshal(response.Body.Bytes(), &listed)).To(Succeed())
			return listed.Workspaces
		}

		It("reads a secret host once and lists it from the cache after a restart", func() {
			hidden := workspaceConnection(sqlServer, "a/hidden", "sqlserver://sa:$(password)@$(properties.host)",
				map[string]string{"host": "secret://db/host", "password": "secret://db/password"})
			open := workspaceConnection(sqlServer, "b/open", "sqlserver://db.example.com", nil)

			Expect(serve(http.MethodGet, "", hidden, open)).To(HaveLen(2))
			Expect(secrets.Actions()).To(BeEmpty(), "listing contacts nothing")

			joined := serve(http.MethodPost, `{}`, hidden, open)
			Expect(joined).To(HaveLen(1))
			Expect(joined[0].Host).To(Equal("db.example.com"))
			Expect(joined[0].Scopes).To(HaveLen(2))
			reads := len(secrets.Actions())
			Expect(reads).To(BeNumerically(">", 0))

			Expect(serve(http.MethodGet, "", hidden, open)).To(HaveLen(1))
			Expect(serve(http.MethodPost, `{}`, hidden, open)).To(HaveLen(1))
			Expect(secrets.Actions()).To(HaveLen(reads), "a remembered host is not read again")

			moved := *hidden
			moved.Properties = map[string]string{"host": "secret://db/other"}
			Expect(serve(http.MethodGet, "", &moved, open)).To(HaveLen(2), "an edited connection does not answer for its old server")
		})

		It("offers what any connection found, and asks each only until all is found", func() {
			logs := workspaceConnection(search, "a/1-logs", "https://search.example.com", nil)
			traces := workspaceConnection(search, "b/2-traces", "https://search.example.com", nil)
			spare := workspaceConnection(search, "c/3-spare", "https://search.example.com", nil)
			detection = func(connection *models.Connection) ([]string, error) {
				return []string{strings.TrimLeft(connection.Name, "123-")}, nil
			}
			for range 2 {
				Expect(serve(http.MethodPost, `{}`, logs, traces, spare)[0].Tools).To(Equal([]string{"logs", "traces", "query", "metrics", "history"}))
				Expect(detected).To(Equal([]string{"1-logs", "2-traces"}))
			}
			Expect(serve(http.MethodGet, "", logs, traces, spare)[0].Tools).To(Equal([]string{"logs", "traces", "query", "metrics", "history"}))
		})

		It("forgets the tools of the cluster a secret address led to before", func() {
			moving := workspaceConnection(search, "a/moving", "https://$(properties.host)", map[string]string{"host": "secret://db/host"})
			Expect(serve(http.MethodPost, `{}`, moving)[0].ToolsDiscovered).To(BeTrue())

			_, err := secrets.CoreV1().Secrets("a").Update(context.Background(), &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "a"},
				Data:       map[string][]byte{"host": []byte("other.example.com")},
			}, metav1.UpdateOptions{})
			Expect(err).NotTo(HaveOccurred())
			detection = func(*models.Connection) ([]string, error) { return nil, errors.New("403 forbidden") }
			for _, listed := range [][]Workspace{serve(http.MethodPost, `{"refresh":true}`, moving), serve(http.MethodGet, "", moving)} {
				Expect(listed[0].Host).To(Equal("other.example.com"))
				Expect(listed[0].ToolsDiscovered).To(BeFalse())
				Expect(listed[0].Tools).To(Equal([]string{"logs", "traces", "query", "metrics", "history"}))
			}
		})

		It("keeps what a later discovery found when an earlier one ends after it", func() {
			connection := workspaceConnection(search, "a/os", "https://search.example.com", nil)
			all := []*models.Connection{connection}
			asking, release := make(chan struct{}), make(chan struct{})
			discoverer := &workspaceDiscoverer{ctx: dbcontext.New(), store: store, detect: func(_ context.Context, _ *models.Connection, refresh bool) ([]string, error) {
				if refresh {
					return []string{"traces"}, nil
				}
				close(asking)
				<-release
				return []string{"logs"}, nil
			}}
			ended := make(chan error, 1)
			go func() {
				_, _, err := discoverer.discover(context.Background(), discoverRequest{All: all, Targets: all})
				ended <- err
			}()
			Eventually(asking).Should(BeClosed())
			_, _, err := discoverer.discover(context.Background(), discoverRequest{All: all, Targets: all, Refresh: true})
			Expect(err).NotTo(HaveOccurred())
			close(release)
			Eventually(ended).Should(Receive(BeNil()))

			known, err := discoverer.known(context.Background(), all)
			Expect(err).NotTo(HaveOccurred())
			Expect(known[connection.ID.String()].Tools).To(Equal([]string{"traces"}))
		})

		It("asks a connection that was denied again, and no other", func() {
			denied := workspaceConnection(search, "a/1-denied", "https://search.example.com", nil)
			allowed := workspaceConnection(search, "b/2-allowed", "https://search.example.com", nil)
			detection = func(connection *models.Connection) ([]string, error) {
				if connection.Name == "1-denied" {
					return nil, errors.New("403 forbidden")
				}
				return []string{"logs"}, nil
			}

			before := serve(http.MethodGet, "", denied, allowed)[0]
			Expect(before.ToolsDiscovered).To(BeFalse())
			Expect(before.Tools).To(Equal([]string{"logs", "traces", "query", "metrics", "history"}))

			after := serve(http.MethodPost, `{}`, denied, allowed)[0]
			Expect(after.ToolsDiscovered).To(BeTrue())
			Expect(after.Tools).To(Equal([]string{"logs", "query", "metrics", "history"}))
			Expect(after.DiscoveredAt).NotTo(BeNil())
			Expect(detected).To(Equal([]string{"1-denied", "2-allowed"}))

			Expect(serve(http.MethodPost, `{}`, denied, allowed)[0].Tools).To(Equal([]string{"logs", "query", "metrics", "history"}))
			Expect(detected).To(Equal([]string{"1-denied", "2-allowed", "1-denied"}), "a remembered answer is not asked for again, a failure is")

			detection = func(*models.Connection) ([]string, error) { return []string{"traces"}, nil }
			Expect(serve(http.MethodPost, `{"refresh":true}`, denied, allowed)[0].Tools).To(Equal([]string{"traces", "query", "metrics", "history"}),
				"the newest answers replace the earlier ones")
			Expect(refreshed).To(Equal([]bool{false, false, false, true, true}))
		})

		It("asks again when the cluster a connection wraps has moved", func() {
			wrapped := workspaceConnection(search, "ns/os", "https://search.example.com", nil)
			spans := workspaceConnection(models.ConnectionTypeOpenTelemetry, "spans", "", map[string]string{"connection": "connection://ns/os"})
			Expect(serve(http.MethodPost, `{"ids":["`+spans.ID.String()+`"]}`, wrapped, spans)[0].ToolsDiscovered).To(BeTrue())
			moved := *wrapped
			moved.URL = "https://other.example.com"
			listed := serve(http.MethodGet, "", &moved, spans)
			Expect(listed).To(HaveLen(1))
			Expect(listed[0].ToolsDiscovered).To(BeFalse())
		})

		It("reports a connection it cannot read on its scope and does not remember the failure", func() {
			broken := workspaceConnection(sqlServer, "a/broken", "secret://malformed", nil)
			Expect(serve(http.MethodPost, `{}`, broken)[0].Scopes[0].Problem).NotTo(BeEmpty())
			listed := serve(http.MethodGet, "", broken)[0]
			Expect(listed.Resolved).To(BeFalse())
			Expect(listed.DiscoveredAt).To(BeNil())
		})

		It("refuses an id it does not list", func() {
			_, err := workspaceTargets(nil, []string{"gone"})
			Expect(err).To(MatchError(`connection "gone" not found`))
		})
	})

	It("is documented in OpenAPI", func() {
		spec := &rpc.OpenAPISpec{Paths: map[string]rpc.OpenAPIPath{}}
		AddConnectionsOpenAPI(spec)
		Expect(spec.Paths[connectionWorkspacesPath]["get"].Summary).To(Equal("List workspaces"))
	})
})

type workspaceCatalog []*models.Connection

func (c workspaceCatalog) ListConnections() ([]*models.Connection, error) { return c, nil }

func (c workspaceCatalog) ResolveConnection(dbcontext.Context, string) (*models.Connection, error) {
	return nil, nil
}
