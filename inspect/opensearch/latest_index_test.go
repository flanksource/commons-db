package opensearchinspect

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"

	dbcontext "github.com/flanksource/commons-db/context"
	inspection "github.com/flanksource/commons-db/inspect"
	logsopensearch "github.com/flanksource/commons-db/logs/opensearch"
	"github.com/flanksource/commons/properties"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	opensearch "github.com/opensearch-project/opensearch-go/v2"
)

// breakerBody is the 429 the shared cluster answered every request with once
// its heap was over the parent breaker's limit.
const breakerBody = `{"error":{"root_cause":[{"type":"circuit_breaking_exception","reason":"[parent] Data too large, data for [<http_request>] would be [8291008504/7.7gb], which is larger than the limit of [8160437862/7.5gb], real usage: [8291008504/7.7gb], new bytes reserved: [0/0b], usages [request=0/0b, fielddata=1756403998/1.6gb, in_flight_requests=182582/178.3kb]","bytes_wanted":8291008504,"bytes_limit":8160437862,"durability":"%s"}],"type":"circuit_breaking_exception","reason":"[parent] Data too large, data for [<http_request>] would be [8291008504/7.7gb], which is larger than the limit of [8160437862/7.5gb], real usage: [8291008504/7.7gb], new bytes reserved: [0/0b], usages [request=0/0b, fielddata=1756403998/1.6gb, in_flight_requests=182582/178.3kb]","bytes_wanted":8291008504,"bytes_limit":8160437862,"durability":"%s"},"status":429}`

const timeCaps = `{"fields":{"startTimeMillis":{"long":{"searchable":true,"aggregatable":true}}}}`

type catIndex struct {
	name    string
	created int64
}

// fakeCluster answers the inspection requests the inspector makes and records
// each one, so a spec can say exactly which requests reached the cluster.
type fakeCluster struct {
	mu        sync.Mutex
	indices   []catIndex
	requests  []string
	fieldCaps func(w http.ResponseWriter, attempt int)
	search    func(w http.ResponseWriter)
	delay     time.Duration
}

func (c *fakeCluster) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodHead {
		return
	}
	time.Sleep(c.delay)
	c.mu.Lock()
	c.requests = append(c.requests, r.URL.Path)
	attempt := c.countLocked("_field_caps")
	indices := append([]catIndex(nil), c.indices...)
	c.mu.Unlock()
	switch {
	case strings.HasPrefix(r.URL.Path, "/_cat/indices/"):
		if got := r.URL.Query().Encode(); got != "format=json&h=index%2Ccreation.date&s=creation.date%3Adesc" {
			http.Error(w, "unexpected _cat/indices parameters "+got, http.StatusBadRequest)
			return
		}
		rows := make([]string, 0, len(indices))
		for _, index := range indices {
			rows = append(rows, fmt.Sprintf(`{"index":%q,"creation.date":"%d"}`, index.name, index.created))
		}
		_, _ = fmt.Fprint(w, "["+strings.Join(rows, ",")+"]")
	case strings.HasSuffix(r.URL.Path, "/_field_caps") && c.fieldCaps != nil:
		c.fieldCaps(w, attempt)
	case strings.HasSuffix(r.URL.Path, "/_field_caps"):
		_, _ = fmt.Fprint(w, timeCaps)
	case strings.HasSuffix(r.URL.Path, "/_search") && c.search != nil:
		c.search(w)
	default:
		http.NotFound(w, r)
	}
}

func (c *fakeCluster) countLocked(suffix string) int {
	count := 0
	for _, path := range c.requests {
		if strings.HasSuffix(path, suffix) {
			count++
		}
	}
	return count
}

func (c *fakeCluster) paths() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.requests...)
}

func (c *fakeCluster) count(fragment string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	count := 0
	for _, path := range c.requests {
		if strings.Contains(path, fragment) {
			count++
		}
	}
	return count
}

func (c *fakeCluster) setIndices(indices ...catIndex) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.indices = indices
}

func startCluster(cluster *fakeCluster) (*httptest.Server, *opensearch.Client) {
	server := httptest.NewServer(http.HandlerFunc(cluster.serve))
	DeferCleanup(server.Close)
	client, err := opensearch.NewClient(opensearch.Config{Addresses: []string{server.URL}})
	Expect(err).NotTo(HaveOccurred())
	return server, client
}

func timeFieldRequest(target Target) FieldRequest {
	return FieldRequest{Target: target, Names: []string{"startTimeMillis"}}
}

var spans = Target{Name: "spans-*", Kind: "pattern"}

var _ = Describe("latest index inspection", func() {
	It("inspects only the newest index behind a wildcard, by creation date rather than name", func() {
		cluster := &fakeCluster{indices: []catIndex{
			{name: "spans-000010", created: 1_000}, {name: "spans-000009", created: 3_000}, {name: "spans-000011", created: 2_000},
		}}
		_, client := startCluster(cluster)
		inspector, err := New(client, Options{})
		Expect(err).NotTo(HaveOccurred())

		catalog, err := inspector.Fields(context.Background(), timeFieldRequest(spans))
		Expect(err).NotTo(HaveOccurred())
		Expect([]any{catalog.Target.Name, catalog.Inspected, len(catalog.Fields), cluster.paths()}).To(Equal([]any{
			"spans-*", "spans-000009", 1, []string{"/_cat/indices/spans-*", "/spans-000009/_field_caps"},
		}))
	})

	It("inspects a concrete index as named, without resolving it", func() {
		cluster := &fakeCluster{}
		_, client := startCluster(cluster)
		inspector, err := New(client, Options{})
		Expect(err).NotTo(HaveOccurred())

		catalog, err := inspector.Fields(context.Background(), timeFieldRequest(Target{Name: "spans-000009", Kind: "index"}))
		Expect(err).NotTo(HaveOccurred())
		Expect([]any{catalog.Inspected, cluster.paths()}).To(Equal([]any{"spans-000009", []string{"/spans-000009/_field_caps"}}))
	})

	It("fails naming the pattern when it matches no index", func() {
		cluster := &fakeCluster{}
		_, client := startCluster(cluster)
		inspector, err := New(client, Options{})
		Expect(err).NotTo(HaveOccurred())

		_, err = inspector.Fields(context.Background(), timeFieldRequest(spans))
		Expect(err).To(MatchError(`no OpenSearch index matches "spans-*"`))
		Expect(cluster.paths()).To(Equal([]string{"/_cat/indices/spans-*"}))
	})

	DescribeTable("reports a concrete index the cluster rejects", func(status int, errorType string, missing bool) {
		cluster := &fakeCluster{fieldCaps: func(w http.ResponseWriter, _ int) {
			w.WriteHeader(status)
			_, _ = fmt.Fprintf(w, `{"error":{"root_cause":[{"type":%[1]q,"reason":"rejected [spans-1]"}],"type":%[1]q,"reason":"rejected [spans-1]"},"status":%[2]d}`, errorType, status)
		}}
		server, client := startCluster(cluster)
		inspector, err := New(client, Options{CacheKey: "rejected:" + server.URL})
		Expect(err).NotTo(HaveOccurred())

		_, err = inspector.Fields(context.Background(), timeFieldRequest(Target{Name: "spans-1", Kind: "index"}))
		if missing {
			Expect(err).To(MatchError(NoIndexError{Pattern: "spans-1"}))
			return
		}
		Expect(err).To(MatchError(ContainSubstring(errorType)))
		Expect(errors.As(err, new(NoIndexError))).To(BeFalse())
	},
		Entry("as missing when it does not exist", http.StatusNotFound, "index_not_found_exception", true),
		Entry("with the cluster's own error otherwise", http.StatusForbidden, "security_exception", false),
	)

	It("reuses one inspection within the TTL and resolves the newest index again after it", func() {
		cluster := &fakeCluster{indices: []catIndex{{name: "spans-2026-11-29", created: 1_000}}}
		server, client := startCluster(cluster)
		inspector, err := New(client, Options{CacheKey: "ttl:" + server.URL})
		Expect(err).NotTo(HaveOccurred())

		for range 3 {
			_, err = inspector.Fields(context.Background(), timeFieldRequest(spans))
			Expect(err).NotTo(HaveOccurred())
		}
		Expect(cluster.paths()).To(Equal([]string{"/_cat/indices/spans-*", "/spans-2026-11-29/_field_caps"}))

		cluster.setIndices(catIndex{name: "spans-2026-11-29", created: 1_000}, catIndex{name: "spans-2026-11-30", created: 2_000})
		advanceClock(inspection.Policy(inspection.CacheClassOpenSearchLatestIndex).InitialFreshFor + time.Second)
		_, err = inspector.Fields(context.Background(), timeFieldRequest(spans))
		Expect(err).NotTo(HaveOccurred())
		Eventually(func() int { return cluster.count("_cat/indices") }).Should(Equal(2))

		Eventually(func() (string, error) {
			catalog, err := inspector.Fields(context.Background(), timeFieldRequest(spans))
			return catalog.Inspected, err
		}).Should(Equal("spans-2026-11-30"))
		Expect(cluster.count("/spans-2026-11-30/_field_caps")).To(Equal(1))
	})

	It("shares one in-flight inspection between concurrent callers", func() {
		cluster := &fakeCluster{indices: []catIndex{{name: "spans-1", created: 1}}, delay: 50 * time.Millisecond}
		server, client := startCluster(cluster)
		inspector, err := New(client, Options{CacheKey: "concurrent:" + server.URL})
		Expect(err).NotTo(HaveOccurred())

		var wait sync.WaitGroup
		failures := make(chan error, 8)
		for range 8 {
			wait.Go(func() {
				if _, err := inspector.Fields(context.Background(), timeFieldRequest(spans)); err != nil {
					failures <- err
				}
			})
		}
		wait.Wait()
		close(failures)
		Expect(failures).To(BeEmpty())
		Expect(cluster.paths()).To(Equal([]string{"/_cat/indices/spans-*", "/spans-1/_field_caps"}))
	})

	It("inspects again after a search fails on an unmapped field", func() {
		cluster := &fakeCluster{
			indices: []catIndex{{name: "spans-1", created: 1}},
			search: func(w http.ResponseWriter) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = fmt.Fprint(w, `{"error":{"root_cause":[{"type":"query_shard_exception","reason":"No mapping found for [traceID] in order to sort on"}],"type":"search_phase_execution_exception","reason":"all shards failed"},"status":400}`)
			},
		}
		server, _ := startCluster(cluster)
		ctx := dbcontext.New()
		searcher, err := logsopensearch.New(ctx, logsopensearch.Backend{Address: server.URL}, nil)
		Expect(err).NotTo(HaveOccurred())
		inspector, err := New(searcher.GetRawClient(), Options{CacheKey: searcher.InspectionKey()})
		Expect(err).NotTo(HaveOccurred())

		_, err = inspector.Fields(ctx, timeFieldRequest(spans))
		Expect(err).NotTo(HaveOccurred())
		_, err = searcher.SearchRaw(ctx, logsopensearch.Request{Index: spans.Name, Query: `{"sort":["traceID"]}`, Limit: "10"})
		Expect(err).To(HaveOccurred())
		_, err = inspector.Fields(ctx, timeFieldRequest(spans))
		Expect(err).NotTo(HaveOccurred())
		Expect([]int{cluster.count("_cat/indices"), cluster.count("_field_caps")}).To(Equal([]int{2, 2}))
	})

	It("retries a cluster that stays out of heap, then fails with a readable error naming the attempts", func() {
		properties.Set("opensearch.breaker.backoff", "1ms")
		DeferCleanup(properties.Unset, "opensearch.breaker.backoff")
		cluster := &fakeCluster{fieldCaps: func(w http.ResponseWriter, _ int) {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = fmt.Fprintf(w, breakerBody, "PERMANENT", "PERMANENT")
		}}
		server, client := startCluster(cluster)
		inspector, err := New(client, Options{})
		Expect(err).NotTo(HaveOccurred())

		_, err = inspector.Fields(context.Background(), timeFieldRequest(Target{Name: "spans-1", Kind: "index"}))
		var breaker *logsopensearch.CircuitBreakerError
		Expect(errors.As(err, &breaker)).To(BeTrue(), "%v", err)
		host := strings.TrimPrefix(server.URL, "http://")
		Expect([]any{err.Error(), breaker.Durability, cluster.paths()}).To(Equal([]any{
			"inspect fields of spans-1: OpenSearch " + host + " is out of heap: parent breaker 7.7gb would exceed limit 7.5gb (fielddata 1.6gb); retry after the cluster recovers (still refused after 4 attempts)",
			"PERMANENT", []string{"/spans-1/_field_caps", "/spans-1/_field_caps", "/spans-1/_field_caps", "/spans-1/_field_caps"},
		}))
	})

	// A parent breaker counts garbage the JVM has not collected yet, so a
	// rejection marked PERMANENT (fielddata is in the total) clears once a
	// collection runs: the request after a pause succeeds.
	It("retries a permanent breaker rejection and succeeds once the heap is collected", func() {
		properties.Set("opensearch.breaker.backoff", "1ms")
		DeferCleanup(properties.Unset, "opensearch.breaker.backoff")
		cluster := &fakeCluster{fieldCaps: func(w http.ResponseWriter, attempt int) {
			if attempt <= 2 {
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = fmt.Fprintf(w, breakerBody, "PERMANENT", "PERMANENT")
				return
			}
			_, _ = fmt.Fprint(w, timeCaps)
		}}
		_, client := startCluster(cluster)
		inspector, err := New(client, Options{})
		Expect(err).NotTo(HaveOccurred())

		catalog, err := inspector.Fields(context.Background(), timeFieldRequest(Target{Name: "spans-1", Kind: "index"}))
		Expect(err).NotTo(HaveOccurred())
		Expect([]any{len(catalog.Fields), len(cluster.paths())}).To(Equal([]any{1, 3}))
	})

	It("retries a 429 that is not a circuit breaker, such as a full search queue", func() {
		properties.Set("opensearch.breaker.backoff", "1ms")
		DeferCleanup(properties.Unset, "opensearch.breaker.backoff")
		cluster := &fakeCluster{fieldCaps: func(w http.ResponseWriter, attempt int) {
			if attempt == 1 {
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = fmt.Fprint(w, `{"error":{"root_cause":[{"type":"es_rejected_execution_exception","reason":"rejected execution of search on queue full"}],"type":"es_rejected_execution_exception","reason":"rejected execution of search on queue full"},"status":429}`)
				return
			}
			_, _ = fmt.Fprint(w, timeCaps)
		}}
		_, client := startCluster(cluster)
		inspector, err := New(client, Options{})
		Expect(err).NotTo(HaveOccurred())

		catalog, err := inspector.Fields(context.Background(), timeFieldRequest(Target{Name: "spans-1", Kind: "index"}))
		Expect(err).NotTo(HaveOccurred())
		Expect([]any{len(catalog.Fields), len(cluster.paths())}).To(Equal([]any{1, 2}))
	})

	It("retries a transient breaker rejection and succeeds once the cluster recovers", func() {
		properties.Set("opensearch.breaker.backoff", "1ms")
		DeferCleanup(properties.Unset, "opensearch.breaker.backoff")
		cluster := &fakeCluster{fieldCaps: func(w http.ResponseWriter, attempt int) {
			if attempt == 1 {
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = fmt.Fprintf(w, breakerBody, "TRANSIENT", "TRANSIENT")
				return
			}
			_, _ = fmt.Fprint(w, timeCaps)
		}}
		_, client := startCluster(cluster)
		inspector, err := New(client, Options{})
		Expect(err).NotTo(HaveOccurred())

		catalog, err := inspector.Fields(context.Background(), timeFieldRequest(Target{Name: "spans-1", Kind: "index"}))
		Expect(err).NotTo(HaveOccurred())
		Expect([]any{len(catalog.Fields), cluster.paths()}).To(Equal([]any{1, []string{"/spans-1/_field_caps", "/spans-1/_field_caps"}}))
	})
})
