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
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gorm.io/gorm"
)

var _ = Describe("OpenSearch format detection", func() {
	mappings := map[string]map[string]string{
		"spans": {"traceID": "keyword", "spanID": "keyword", "startTimeMillis": "date", "startTime": "long", "operationName": "keyword", "duration": "long"},
		"podlogs": {"@timestamp": "date", "message": "text", "kubernetes_namespace_name": "text", "kubernetes_namespace_name.keyword": "keyword",
			"kubernetes_pod_name": "text", "kubernetes_container_name": "text", "log_level": "text"},
		"metrics": {"@timestamp": "date", "cpu": "double"},
	}
	var get func(path string) *httptest.ResponseRecorder

	BeforeEach(func() {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer GinkgoRecover()
			w.Header().Set("Content-Type", "application/json")
			if r.Method == http.MethodHead {
				return
			}
			if r.URL.Path == "/_cat/indices/otel-traces-*" {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			if opensearchtest.ServeNewestIndex(w, r) {
				return
			}
			if strings.Contains(r.URL.Path, "/_resolve/") {
				_, _ = w.Write([]byte(`{"indices":[{"name":"metrics"},{"name":"podlogs"},{"name":"spans"},{"name":".kibana_1"}]}`))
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
		connection := models.Connection{ID: uuid.New(), Name: "search", Type: models.ConnectionTypeOpenSearch, URL: upstream.URL}
		Expect(db.Create(&connection).Error).To(Succeed())
		handler := newConnectionBrowserHandler("/api/v1", dbcontext.NewContext(context.Background()).WithDB(db, nil), http.NotFoundHandler())
		get = func(path string) *httptest.ResponseRecorder {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/connection/"+connection.ID.String()+"/browser/"+path, nil))
			return response
		}
	})

	It("offers what each known index family can be used for", func() {
		response := get("formats")
		Expect(response.Code).To(Equal(http.StatusOK), response.Body.String())
		var result struct {
			Formats []struct {
				Format, Signal, Index, Problem string
				Properties                     map[string]string
				Profile                        json.RawMessage
			}
		}
		Expect(json.Unmarshal(response.Body.Bytes(), &result)).To(Succeed())
		Expect(result.Formats).To(HaveLen(2))

		logs, spans := result.Formats[0], result.Formats[1]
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

	It("names a missing trace index with a code the page can act on", func() {
		response := get("traces?lookback=1h")
		Expect(response.Code).To(Equal(http.StatusNotFound))
		var failure struct{ Code, Message string }
		Expect(json.Unmarshal(response.Body.Bytes(), &failure)).To(Succeed(), response.Body.String())
		Expect(failure.Code).To(Equal("trace_index_not_found"))
		Expect(failure.Message).To(ContainSubstring(`no OpenSearch index matches "otel-traces-*"`))
	})
})
