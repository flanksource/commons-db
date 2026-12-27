package serveractivity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/tracing"
	"github.com/flanksource/commons-db/tracing/tracingtest"
)

type fakeServer struct {
	reads  atomic.Int64
	closed atomic.Bool
	answer func(read int64) (reading, error)
}

func (f *fakeServer) read(context.Context) (reading, error) { return f.answer(f.reads.Add(1)) }
func (f *fakeServer) close() error                          { f.closed.Store(true); return nil }

func envOf(fake *fakeServer) tracingtest.Env {
	return tracingtest.NewEnv(map[string]tracing.TracePlugin{
		KindName: newKind(func(dbcontext.Context, string) (server, error) { return fake, nil }),
	})
}

func progressOf(info query.SessionInfo) Progress {
	var progress Progress
	encoded, err := json.Marshal(tracingtest.Summary(info).Report)
	Expect(err).NotTo(HaveOccurred())
	Expect(json.Unmarshal(encoded, &progress)).To(Succeed())
	return progress
}

var _ = Describe("server activity", func() {
	const start = `{"connection":"connection://db","every":"1s"}`

	It("keeps every measurement and the last sight of each request", func() {
		fake := &fakeServer{answer: func(read int64) (reading, error) {
			at := time.Date(2026, 12, 1, 10, 0, int(read), 0, time.UTC)
			return reading{records: []Record{
				metricsRecord(at, "postgres", "", map[string]float64{"cpu.percent": float64(read)}),
				{Key: "request/7", Record: RecordRequest, SampledAt: at, ElapsedMs: float64(read * 1000), Statement: "SELECT 1"},
			}}, nil
		}}
		env := envOf(fake)
		session := env.Start(KindName, start)
		Eventually(fake.reads.Load).WithTimeout(5 * time.Second).Should(BeNumerically(">=", 2))
		session.Stop("spec")
		info := tracingtest.Ended(session)
		Expect(info.State).To(Equal(query.SessionStopped))
		rows := env.Rows(info)
		var measured, requests int
		for _, row := range rows {
			if row["record"] == RecordRequest {
				requests++
				Expect(row["elapsedMs"]).To(BeNumerically("==", fake.reads.Load()*1000))
			} else {
				measured++
			}
		}
		Expect(measured).To(BeNumerically("==", fake.reads.Load()))
		Expect(requests).To(Equal(1))
		Expect(fake.closed.Load()).To(BeTrue())
	})

	It("refuses to start on a server it cannot read", func() {
		fake := &fakeServer{answer: func(int64) (reading, error) { return reading{}, errors.New("login failed") }}
		env := envOf(fake)
		_, err := env.Runtime.Start(dbcontext.New(), tracing.StartRequest{Kind: KindName, Params: json.RawMessage(start)})
		Expect(err).To(MatchError(ContainSubstring("login failed")))
		Expect(fake.closed.Load()).To(BeTrue())
	})

	It("rides out a failed reading, telling why until one succeeds", func() {
		var recovered atomic.Bool
		fake := &fakeServer{answer: func(read int64) (reading, error) {
			if read > 1 && !recovered.Load() {
				return reading{}, errors.New("connection reset")
			}
			return reading{unavailable: []string{"memory: denied"}}, nil
		}}
		session := envOf(fake).Start(KindName, start)
		Eventually(func() string { return progressOf(session.Snapshot()).Problem }).WithTimeout(5 * time.Second).Should(Equal("connection reset"))
		recovered.Store(true)
		Eventually(func() Progress { return progressOf(session.Snapshot()) }).WithTimeout(5 * time.Second).
			Should(And(HaveField("Problem", ""), HaveField("Unavailable", ConsistOf("memory: denied"))))
	})

	It("refuses params it cannot read with", func() {
		for params, problem := range map[string]string{
			`{}`: "connection is required",
			`{"connection":"connection://db","every":"10ms"}`: "shorter than",
			`{"connection":"connection://db","every":"soon"}`: "not a duration",
		} {
			Expect(Kind().ValidateParams(json.RawMessage(params))).To(MatchError(ContainSubstring(problem)))
		}
	})

	It("reads an OpenSearch cluster and the searches on it", func() {
		var rejected atomic.Int64
		cluster := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.URL.Path == "/_tasks":
				_, _ = fmt.Fprint(w, `{"tasks":[{"node":"n1","id":3,"action":"indices:data/read/search","description":"indices[logs-*]","running_time_in_nanos":2000000}]}`)
			case r.URL.Path == "/_cluster/health":
				_, _ = fmt.Fprint(w, `{"cluster_name":"logs","status":"yellow","active_shards_percent_as_number":90,"unassigned_shards":3}`)
			case strings.HasPrefix(r.URL.Path, "/_nodes/"):
				_, _ = fmt.Fprintf(w, `{"nodes":{"n1":{"jvm":{"mem":{"heap_used_percent":70}},"os":{"cpu":{"percent":40}},"thread_pool":{"search":{"active":1,"queue":2,"rejected":%d}}}}}`, rejected.Add(5))
			}
		}))
		DeferCleanup(cluster.Close)
		ctx := dbcontext.New().WithConnectionResolver(func(dbcontext.Context, string) (*models.Connection, error) {
			return &models.Connection{Name: "logs", Type: models.ConnectionTypeOpenSearch, URL: cluster.URL}, nil
		})
		opened, err := openServer(ctx, "connection://logs")
		Expect(err).NotTo(HaveOccurred())
		first, err := opened.read(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(first.records).To(HaveLen(2))
		Expect(first.records[0].State).To(Equal("yellow"))
		Expect(first.records[0].Metrics).To(Equal(map[string]float64{
			"cpu.percent": 40, "heap.percent": 70, "search.queue": 2, "requests.active": 1,
			"shards.active": 90, "shards.unassigned": 3, "tasks.pending": 0,
		}))
		Expect(first.records[1]).To(And(HaveField("Request", "n1:3"), HaveField("Statement", "indices[logs-*]"), HaveField("ElapsedMs", 2.0)))
		second, err := opened.read(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(second.records[0].Metrics).To(HaveKey("search.rejected"))
	})
})
