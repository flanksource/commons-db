package connections

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/inspect/opensearch/opensearchtest"
	sqlite "github.com/flanksource/commons-db/internal/gormsqlite"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/types"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gorm.io/gorm"
)

type detectedFormat struct {
	Format, Signal, Index, Problem string
	Current                        bool
	Properties                     map[string]string
	Profile                        json.RawMessage
}

var _ = Describe("OpenSearch format detection", func() {
	mappings := map[string]map[string]string{
		"spans": {"traceID": "keyword", "spanID": "keyword", "startTimeMillis": "date", "startTime": "long", "operationName": "keyword", "duration": "long"},
		"podlogs": {"@timestamp": "date", "message": "text", "kubernetes_namespace_name": "text", "kubernetes_namespace_name.keyword": "keyword",
			"kubernetes_pod_name": "text", "kubernetes_container_name": "text", "log_level": "text"},
		"metrics":   {"@timestamp": "date", "cpu": "double"},
		"workspans": {"traceId": "keyword", "spanId": "keyword", "@timestamp": "date", "duration": "long"},
	}
	var (
		save     func(models.Connection) uuid.UUID
		get      func(id uuid.UUID, path string) *httptest.ResponseRecorder
		upstream *httptest.Server
		handler  *connectionBrowserHandler
	)
	formats := func(id uuid.UUID) []detectedFormat {
		response := get(id, "formats")
		Expect(response.Code).To(Equal(http.StatusOK), response.Body.String())
		var result struct{ Formats []detectedFormat }
		Expect(json.Unmarshal(response.Body.Bytes(), &result)).To(Succeed())
		return result.Formats
	}

	BeforeEach(func() {
		upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer GinkgoRecover()
			w.Header().Set("Content-Type", "application/json")
			if r.Method == http.MethodHead {
				return
			}
			if r.URL.Path == "/_cat/indices/otel-traces-*" {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			if r.URL.Path == "/retired-spans/_field_caps" {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":{"type":"index_not_found_exception","reason":"no such index [retired-spans]"},"status":404}`))
				return
			}
			if opensearchtest.ServeNewestIndex(w, r) {
				return
			}
			if strings.Contains(r.URL.Path, "/_resolve/") {
				_, _ = w.Write([]byte(`{"indices":[{"name":"metrics"},{"name":"podlogs"},{"name":"spans"},{"name":"workspans"},{"name":".kibana_1"}]}`))
				return
			}
			index := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")[0]
			if strings.Contains(r.URL.Path, "/_mapping/field/") {
				_, _ = w.Write([]byte(`{"spans":{"mappings":{"startTimeMillis":{"full_name":"startTimeMillis","mapping":{"startTimeMillis":{"type":"date","format":"epoch_millis"}}}}}}`))
				return
			}
			fields := map[string]any{}
			for name, typ := range mappings[index] {
				fields[name] = map[string]any{typ: map[string]any{"searchable": true, "aggregatable": typ != "text"}}
			}
			Expect(json.NewEncoder(w).Encode(map[string]any{"fields": fields})).To(Succeed())
		}))
		DeferCleanup(upstream.Close)
		db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
		Expect(err).NotTo(HaveOccurred())
		Expect(db.Exec(`CREATE TABLE connections (id TEXT PRIMARY KEY, name TEXT, namespace TEXT, source TEXT, type TEXT, url TEXT, username TEXT, password TEXT, properties TEXT, secrets TEXT, certificate TEXT, insecure_tls NUMERIC, created_at DATETIME, updated_at DATETIME, created_by TEXT)`).Error).To(Succeed())
		save = func(connection models.Connection) uuid.UUID {
			connection.ID = uuid.New()
			if connection.Type != models.ConnectionTypeOpenTelemetry {
				connection.URL = upstream.URL
			}
			Expect(db.Create(&connection).Error).To(Succeed())
			return connection.ID
		}
		handler = newConnectionBrowserHandler("/api/v1", dbcontext.NewContext(context.Background()).WithDB(db, nil), http.NotFoundHandler())
		get = func(id uuid.UUID, path string) *httptest.ResponseRecorder {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/connection/"+id.String()+"/browser/"+path, nil))
			return response
		}
	})

	It("offers what each known index family can be used for", func() {
		found := formats(save(models.Connection{Name: "search", Type: models.ConnectionTypeOpenSearch}))
		Expect(found).To(HaveLen(3))

		logs, spans := found[0], found[1]
		Expect(found[2].Problem).To(ContainSubstring("duration has no recognized source unit"))
		Expect([]any{spans.Format, spans.Signal, spans.Index, spans.Problem, spans.Properties}).To(Equal(
			[]any{"jaeger", "traces", "spans", "", map[string]string{"index": "spans", "format": "jaeger"}}))
		Expect([]string{logs.Format, logs.Signal, logs.Index}).To(Equal([]string{"kubernetes-flat", "logs", "podlogs"}))

		var profile query.Profile
		Expect(json.Unmarshal(logs.Profile, &profile)).To(Succeed())
		profile.Name, profile.Provider.Connection = "pod-logs", "connection://search"
		Expect(profile.Validate()).To(Succeed(), "a draft must be a profile the editor can save")
		names := []string{}
		for _, column := range profile.Columns {
			names = append(names, column.Name)
		}
		Expect(names).To(Equal([]string{"timestamp", "log_level", "kubernetes_container_name", "kubernetes_pod_name", "message"}))
		Expect(profile.Provider.Options["index"]).To(Equal("podlogs"))
	})

	It("reads an OpenTelemetry connection's formats with the index and span layout its nested connection sets", func() {
		save(models.Connection{Name: "search", Type: models.ConnectionTypeOpenSearch, Properties: types.JSONStringMap{
			"index": "workspans", "span_layout": `{"fields":{"duration_ms":{"source":"duration","unit":"us"}}}`,
		}})
		found := formats(save(models.Connection{Name: "traces", Type: models.ConnectionTypeOpenTelemetry,
			Properties: types.JSONStringMap{"connection": "connection://search"}}))
		Expect(found).To(ContainElement(And(HaveField("Index", "workspans"), HaveField("Problem", ""), HaveField("Current", true))))
	})

	It("detects a workspace's tools through a stored connection's own references", func() {
		stored := &models.Connection{ID: uuid.New(), Name: "search", Type: models.ConnectionTypeOpenSearch, URL: "$(properties.host)", Password: "hunter2",
			Properties: types.JSONStringMap{"host": upstream.URL}}
		found, err := handler.searchTools(context.Background(), stored, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(found).To(Equal([]string{"logs", "traces"}))
		Expect(stored.URL).To(Equal("$(properties.host)"), "the stored connection keeps its references")
	})

	It("keeps a resolved credential out of a failed detection", func() {
		stored := &models.Connection{ID: uuid.New(), Name: "search", Type: models.ConnectionTypeOpenSearch, URL: "http://$(properties.host)/?token=$(password)", Password: "hunter2",
			Properties: types.JSONStringMap{"host": "127.0.0.1:1"}}
		_, err := handler.searchTools(context.Background(), stored, false)
		Expect(err).To(MatchError(And(ContainSubstring("127.0.0.1:1"), Not(ContainSubstring("hunter2")))))
	})

	DescribeTable("names a missing trace index with a code the page can act on", func(connectionType string, properties types.JSONStringMap, index string) {
		response := get(save(models.Connection{Name: "search", Type: connectionType, Properties: properties}), "traces?lookback=1h")
		Expect(response.Code).To(Equal(http.StatusNotFound), response.Body.String())
		var failure struct {
			Code, Message string
			Context       map[string]any
		}
		Expect(json.Unmarshal(response.Body.Bytes(), &failure)).To(Succeed(), response.Body.String())
		Expect(failure.Code).To(Equal("trace_index_not_found"))
		Expect(failure.Message).To(ContainSubstring(`no OpenSearch index matches "` + index + `"`))
		Expect(failure.Context).To(Equal(map[string]any{"index": index}))
	},
		Entry("on OpenSearch", models.ConnectionTypeOpenSearch, nil, "otel-traces-*"),
		Entry("on Elasticsearch", models.ConnectionTypeElasticSearch, nil, "otel-traces-*"),
		Entry("for an index the connection names", models.ConnectionTypeElasticSearch, types.JSONStringMap{"index": "retired-spans"}, "retired-spans"))
})
