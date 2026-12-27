package serveractivity

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"time"

	opensearch "github.com/opensearch-project/opensearch-go/v2"

	"github.com/flanksource/commons-db/connection"
	dbcontext "github.com/flanksource/commons-db/context"
	logsopensearch "github.com/flanksource/commons-db/logs/opensearch"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/query/searchactivity"
	"github.com/flanksource/commons-db/query/sqlactivity"
)

// server is an open server a capture reads again and again.
type server interface {
	read(context.Context) (reading, error)
	close() error
}

type reading struct {
	records     []Record
	unavailable []string
}

func openServer(ctx dbcontext.Context, reference string) (server, error) {
	conn, err := dbcontext.HydrateConnectionByURL(ctx, reference)
	if err != nil {
		return nil, err
	}
	switch conn.Type {
	case models.ConnectionTypePostgres:
		return openSQL(ctx, conn, sqlactivity.EnginePostgres)
	case models.ConnectionTypeSQLServer:
		return openSQL(ctx, conn, sqlactivity.EngineSQLServer)
	case models.ConnectionTypeOpenTelemetry:
		outer, err := connection.NewOpenTelemetry(conn)
		if err != nil {
			return nil, err
		}
		if conn, err = outer.ResolveOpenSearch(ctx); err != nil {
			return nil, err
		}
		return openCluster(ctx, conn)
	case models.ConnectionTypeOpenSearch, models.ConnectionTypeElasticSearch:
		return openCluster(ctx, conn)
	default:
		return nil, fmt.Errorf("connection %q has type %q; server activity reads postgres, sql_server and opensearch", conn.Name, conn.Type)
	}
}

type sqlServer struct {
	db       *sql.DB
	engine   string
	previous sqlactivity.Metrics
	readAt   time.Time
}

func openSQL(ctx dbcontext.Context, conn *models.Connection, engine string) (server, error) {
	var target connection.SQLConnection
	if err := target.FromModel(*conn); err != nil {
		return nil, err
	}
	if engine == sqlactivity.EngineSQLServer {
		// The reading is of the whole server, so a database that is offline or
		// gone must not stop it.
		login, err := target.UseDefaultDatabase()
		if err != nil {
			return nil, err
		}
		target = login
	}
	db, err := target.Client(ctx)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return &sqlServer{db: db, engine: engine}, nil
}

func (s *sqlServer) close() error { return s.db.Close() }

func (s *sqlServer) read(ctx context.Context) (reading, error) {
	requests, err := sqlactivity.Read(ctx, s.db, s.engine, sqlactivity.Filter{})
	if err != nil {
		return reading{}, err
	}
	metrics, err := sqlactivity.ReadMetrics(ctx, s.db, s.engine)
	if err != nil {
		return reading{}, err
	}
	now, elapsed := time.Now(), time.Duration(0)
	if !s.readAt.IsZero() {
		elapsed = now.Sub(s.readAt)
	}
	at := requests.ServerTime.UTC()
	result := reading{unavailable: metrics.Unavailable}
	active, blocked := map[string]float64{}, map[string]float64{}
	for _, sample := range requests.Rows {
		active[""]++
		active[sample.Database]++
		if sample.Blocked {
			blocked[""]++
			blocked[sample.Database]++
		}
		result.records = append(result.records, requestRecord(sample))
	}
	add := func(database string, values map[string]float64) {
		values["requests.active"], values["requests.blocked"] = active[database], blocked[database]
		result.records = append(result.records, metricsRecord(at, s.engine, database, values))
	}
	for name, values := range metrics.Since(s.previous, elapsed) {
		if name == "" || active[name] > 0 || busy(values) {
			add(name, values)
		}
	}
	s.previous, s.readAt = metrics, now
	return result, nil
}

func busy(values map[string]float64) bool {
	for _, value := range values {
		if value != 0 {
			return true
		}
	}
	return false
}

func metricsRecord(at time.Time, engine, database string, values map[string]float64) Record {
	return Record{
		Key:    fmt.Sprintf("metrics/%s/%d", database, at.UnixNano()),
		Record: RecordMetrics, SampledAt: at, Engine: engine, Database: database, Metrics: values,
	}
}

func requestRecord(sample sqlactivity.Sample) Record {
	record := Record{
		// A session runs one request after another: its start tells them apart.
		Key:    fmt.Sprintf("request/%d/%d/%d", sample.SessionID, sample.RequestID, sample.StartedAt.UnixMilli()),
		Record: RecordRequest, SampledAt: sample.SampledAt.UTC(), Engine: sample.Engine, Database: sample.Database,
		Request: strconv.FormatInt(sample.SessionID, 10), State: sample.State, Wait: sample.WaitType,
		User: sample.User, Application: sample.Application, Client: sample.ClientHost,
		StartedAt: sample.StartedAt.UTC(), ElapsedMs: sample.ElapsedMs, CPUMs: sample.CPUMs, MemoryBytes: sample.MemoryBytes,
		Reads: sample.LogicalReads, Statement: sample.SQL,
	}
	if sample.Blocked {
		record.BlockedBy = strconv.FormatInt(sample.BlockedBy, 10)
	}
	return record
}

type cluster struct {
	client   *opensearch.Client
	previous sqlactivity.Reading
	readAt   time.Time
}

func openCluster(ctx dbcontext.Context, conn *models.Connection) (server, error) {
	target, err := connection.NewHTTPConnection(ctx, *conn)
	if err != nil {
		return nil, err
	}
	client, err := logsopensearch.NewClient(ctx, logsopensearch.Backend{Address: target.URL}, target.Transport())
	if err != nil {
		return nil, err
	}
	return &cluster{client: client}, nil
}

func (*cluster) close() error { return nil }

func (c *cluster) read(ctx context.Context) (reading, error) {
	snapshot, err := searchactivity.ReadCluster(ctx, c.client)
	if err != nil {
		return reading{}, err
	}
	summary, elapsed := snapshot.Summary, time.Duration(0)
	if !c.readAt.IsZero() {
		elapsed = summary.SampledAt.Sub(c.readAt)
	}
	measured := clusterReading(summary)
	values := measured.Since(c.previous, elapsed)
	values["requests.active"] = float64(len(snapshot.Searches))
	c.previous, c.readAt = measured, summary.SampledAt

	overall := metricsRecord(summary.SampledAt, searchactivity.EngineOpenSearch, "", values)
	overall.State = summary.Status
	result := reading{records: []Record{overall}}
	for _, search := range snapshot.Searches {
		result.records = append(result.records, Record{
			Key: "request/" + search.TaskID, Record: RecordRequest, SampledAt: search.SampledAt, Engine: search.Engine,
			Request: search.TaskID, State: search.State, Client: search.QueryID, StartedAt: search.StartedAt,
			ElapsedMs: search.ElapsedMs, CPUMs: search.CPUMs, MemoryBytes: search.MemoryBytes, Statement: search.Description,
		})
	}
	return result, nil
}

func clusterReading(summary searchactivity.Sample) sqlactivity.Reading {
	measured := sqlactivity.Reading{
		Gauges: map[string]float64{
			"shards.active": summary.ActiveShardsPercent, "shards.unassigned": float64(summary.UnassignedShards),
			"tasks.pending": float64(summary.PendingTasks),
		},
		Counters: map[string]float64{},
	}
	for name, value := range map[string]*float64{"cpu.percent": summary.CPUPercent, "heap.percent": summary.HeapPercent} {
		if value != nil {
			measured.Gauges[name] = *value
		}
	}
	if summary.SearchQueue != nil {
		measured.Gauges["search.queue"] = float64(*summary.SearchQueue)
	}
	if summary.SearchRejected != nil {
		measured.Counters["search.rejected"] = float64(*summary.SearchRejected)
	}
	return measured
}
