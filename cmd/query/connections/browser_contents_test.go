package connections

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"

	"github.com/DATA-DOG/go-sqlmock"
	dbconnection "github.com/flanksource/commons-db/connection"
	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/types"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
)

type onlyConnection struct{ connection *models.Connection }

func (o onlyConnection) ListConnections() ([]*models.Connection, error) {
	return []*models.Connection{o.connection}, nil
}

func (o onlyConnection) ResolveConnection(dbcontext.Context, string) (*models.Connection, error) {
	return o.connection, nil
}

var _ = Describe("Connection contents", func() {
	list := func(conn *models.Connection, configure func(*connectionBrowserHandler)) *httptest.ResponseRecorder {
		handler := newConnectionBrowserHandler("/api/v1", dbcontext.New(), http.NotFoundHandler())
		if configure != nil {
			configure(handler)
		}
		conn.ID, conn.Name = uuid.New(), "source"
		handler.virtual = onlyConnection{conn}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/connection/"+conn.ID.String()+"/browser/contents", nil))
		return response
	}

	It("lists a server's databases, its own system ones last", func() {
		client, mock, err := sqlmock.New()
		Expect(err).NotTo(HaveOccurred())
		mock.ExpectQuery("FROM sys.databases").WillReturnRows(sqlmock.NewRows([]string{"name"}).AddRow("master").AddRow("orders").AddRow("tempdb").AddRow("users"))
		mock.ExpectClose()

		response := list(&models.Connection{Type: models.ConnectionTypeSQLServer, URL: "server=mssql.example;encrypt=disable"}, func(handler *connectionBrowserHandler) {
			handler.openSQLClient = func(context.Context, dbconnection.SQLConnection) (*sql.DB, error) { return client, nil }
		})

		Expect(response.Code).To(Equal(http.StatusOK), response.Body.String())
		Expect(response.Body.String()).To(MatchJSON(`{"kind":"database","items":[{"name":"orders"},{"name":"users"},{"name":"master"},{"name":"tempdb"}]}`))
		Expect(mock.ExpectationsWereMet()).To(Succeed())
	})

	It("lists a search cluster's indexes, rotated ones as their pattern", func() {
		cluster := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/_resolve/index/*" {
				_, _ = w.Write([]byte(`{"indices":[{"name":"logs-2026.07.12"},{"name":"logs-2026.07.13"},{"name":"audit"},{"name":".kibana","attributes":["hidden"]}],"aliases":[],"data_streams":[]}`))
			}
		}))
		DeferCleanup(cluster.Close)

		response := list(&models.Connection{Type: models.ConnectionTypeOpenSearch, URL: cluster.URL}, nil)

		Expect(response.Code).To(Equal(http.StatusOK), response.Body.String())
		Expect(response.Body.String()).To(MatchJSON(`{"kind":"index","items":[{"name":"audit"},{"name":"logs-*","description":"2 indexes"}]}`))
	})

	DescribeTable("lists a cluster's namespaces", func(properties types.JSONStringMap, expected string) {
		response := list(&models.Connection{Type: models.ConnectionTypeKubernetes, Properties: properties}, func(handler *connectionBrowserHandler) {
			handler.kubernetesClient = func(context.Context, *models.Connection) (kubernetes.Interface, error) {
				return fake.NewSimpleClientset(
					&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "payments"}},
					&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "platform"}},
				), nil
			}
		})
		Expect(response.Code).To(Equal(http.StatusOK), response.Body.String())
		Expect(response.Body.String()).To(MatchJSON(expected))
	},
		Entry("all of them", nil, `{"kind":"namespace","items":[{"name":"payments"},{"name":"platform"}]}`),
		Entry("only the one the connection reads", types.JSONStringMap{dbcontext.KubeNamespaceProperty: "payments"}, `{"kind":"namespace","items":[{"name":"payments"}]}`),
	)

	It("refuses a connection that holds none of them", func() {
		response := list(&models.Connection{Type: models.ConnectionTypePrometheus, URL: "http://prometheus.example"}, nil)
		Expect(response.Code).To(Equal(http.StatusUnprocessableEntity))
		Expect(response.Body.String()).To(ContainSubstring("has no databases, indexes or namespaces"))
	})
})
