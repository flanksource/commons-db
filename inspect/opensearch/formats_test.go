package opensearchinspect

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	opensearch "github.com/opensearch-project/opensearch-go/v2"
)

// formatCluster serves each family's newest index and mapping, by index name.
func formatCluster(resolve string, created map[string]int64, mappings map[string][]string) *Inspector {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer GinkgoRecover()
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "_resolve") {
			_, _ = fmt.Fprint(w, resolve)
			return
		}
		if pattern, ok := strings.CutPrefix(r.URL.Path, "/_cat/indices/"); ok {
			rows := []map[string]string{}
			for name, millis := range created {
				if name == pattern || strings.HasSuffix(pattern, "*") && strings.HasPrefix(name, strings.TrimSuffix(pattern, "*")) {
					rows = append(rows, map[string]string{"index": name, "creation.date": fmt.Sprint(millis)})
				}
			}
			Expect(json.NewEncoder(w).Encode(rows)).To(Succeed())
			return
		}
		index := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/"), "/_field_caps")
		names, ok := mappings[index]
		if !ok {
			http.Error(w, `{"error":{"type":"index_not_found_exception","reason":"no such index"},"status":404}`, http.StatusNotFound)
			return
		}
		fields := map[string]any{}
		for _, name := range names {
			fields[name] = map[string]any{"keyword": map[string]any{"searchable": true, "aggregatable": true}}
		}
		Expect(json.NewEncoder(w).Encode(map[string]any{"fields": fields})).To(Succeed())
	}))
	DeferCleanup(server.Close)
	client, err := opensearch.NewClient(opensearch.Config{Addresses: []string{server.URL}})
	Expect(err).NotTo(HaveOccurred())
	inspector, err := New(client, Options{})
	Expect(err).NotTo(HaveOccurred())
	return inspector
}

func resolved(names ...string) string {
	indices := []map[string]string{}
	for _, name := range names {
		indices = append(indices, map[string]string{"name": name})
	}
	encoded, err := json.Marshal(map[string]any{"indices": indices})
	Expect(err).NotTo(HaveOccurred())
	return string(encoded)
}

var _ = Describe("known formats", func() {
	DescribeTable("recognises", func(format string, fields ...string) {
		catalog, err := formatCluster(resolved("data"), map[string]int64{"data": 1}, map[string][]string{"data": fields}).
			DetectFormats(context.Background(), TargetRequest{})
		Expect(err).NotTo(HaveOccurred())
		names := []string{}
		for _, detected := range catalog.Formats {
			names = append(names, detected.Format)
		}
		if format == "" {
			Expect(names).To(BeEmpty())
			return
		}
		Expect(names).To(Equal([]string{format}))
	},
		Entry("Jaeger", "jaeger", "traceID", "spanID", "startTimeMillis", "operationName", "duration"),
		Entry("Data Prepper", "data-prepper", "traceId", "spanId", "startTime", "durationInNanos", "name"),
		Entry("Elastic APM", "elastic-apm", "trace.id", "span.id", "@timestamp", "span.duration.us", "message"),
		Entry("OpenTelemetry spans", "otel", "trace_id", "span_id", "@timestamp", "duration"),
		Entry("flattened Kubernetes logs", "kubernetes-flat", "@timestamp", "message", "kubernetes_namespace_name"),
		Entry("nested Kubernetes logs", "kubernetes", "@timestamp", "log", "kubernetes.namespace_name"),
		Entry("ECS logs", "ecs", "@timestamp", "message", "log.level"),
		Entry("OpenTelemetry logs", "otel-logs", "body", "severityText", "observedTimestamp"),
		Entry("plain logs", "logs", "@timestamp", "message"),
		Entry("nothing in a Jaeger service list", "", "serviceName", "operationName"),
		Entry("nothing in a service map", "", "serviceName", "destination.resource", "traceGroupName"),
		Entry("nothing in unrelated data", "", "@timestamp", "cpu"),
	)

	It("lists each family once, the newest first, skipping system indexes", func() {
		jaeger := []string{"traceID", "spanID", "startTimeMillis", "operationName", "duration"}
		logs := []string{"@timestamp", "message"}
		created := map[string]int64{"span-2026-01-01": 1000, "span-2026-01-02": 2000, "logs-2026-01-03": 2500, "logs-2026-01-04": 3000, ".kibana_1": 9000}
		catalog, err := formatCluster(resolved("span-2026-01-01", "span-2026-01-02", "logs-2026-01-03", "logs-2026-01-04", ".kibana_1"), created,
			map[string][]string{"span-2026-01-02": jaeger, "logs-2026-01-04": logs, ".kibana_1": logs}).
			DetectFormats(context.Background(), TargetRequest{})
		Expect(err).NotTo(HaveOccurred())
		for index := range catalog.Formats {
			catalog.Formats[index].Fields = nil
		}
		Expect(catalog).To(Equal(FormatCatalog{Formats: []DetectedFormat{
			{Format: "logs", Title: "Logs", Signal: SignalLogs, Index: "logs-*", Newest: LatestIndex{Index: "logs-2026-01-04", Created: time.UnixMilli(3000).UTC()}},
			{Format: "jaeger", Title: "Jaeger spans", Signal: SignalTraces, Index: "span-*", Newest: LatestIndex{Index: "span-2026-01-02", Created: time.UnixMilli(2000).UTC()}},
		}}))
	})

	It("says what it could not read, and fails only when it read nothing", func() {
		logs := []string{"@timestamp", "message"}
		created := map[string]int64{"good": 1, "gone": 1}
		catalog, err := formatCluster(resolved("good", "gone"), created, map[string][]string{"good": logs}).DetectFormats(context.Background(), TargetRequest{})
		Expect(err).NotTo(HaveOccurred())
		Expect(catalog.Formats).To(HaveLen(1))
		Expect(catalog.TruncateReason).To(ContainSubstring("1 of 2 index families could not be read"))

		_, err = formatCluster(resolved("gone"), created, nil).DetectFormats(context.Background(), TargetRequest{})
		Expect(err).To(MatchError(ContainSubstring("no such index")))
	})

	It("says when a cluster has more families than it checks", func() {
		names, created, mappings := []string{}, map[string]int64{}, map[string][]string{}
		for number := range maxFormatCandidates + 1 {
			name := fmt.Sprintf("app%c%c", 'a'+number/26, 'a'+number%26)
			names, created[name], mappings[name] = append(names, name), 1, []string{"cpu"}
		}
		catalog, err := formatCluster(resolved(names...), created, mappings).DetectFormats(context.Background(), TargetRequest{})
		Expect(err).NotTo(HaveOccurred())
		Expect(catalog.TruncateReason).To(Equal("only the first 50 index families were checked"))
	})
})
