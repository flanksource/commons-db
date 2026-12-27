// Package serveractivity is the server_activity trace kind: what a Postgres,
// SQL Server or OpenSearch server measures and runs, read at an interval.
package serveractivity

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/recordresults"
	"github.com/flanksource/commons-db/tracing"
)

// KindName is the name the kind is served as.
const KindName = "server_activity"

const (
	defaultEvery = 10 * time.Second
	// MinEvery is the shortest interval: every reading asks the server itself.
	MinEvery = time.Second
	// readTimeout bounds one reading, so a server that hangs is a failed one.
	readTimeout = 15 * time.Second
	// maxFailures is how many readings in a row may fail before a capture does.
	maxFailures = 5
	// maxText is where a statement is cut.
	maxText = 8 << 10
)

// Params choose the server read and how often.
type Params struct {
	Connection string `json:"connection" clicky:"required,title=Connection"`
	// Every is how often the server is read, such as 10s.
	Every string `json:"every,omitempty" clicky:"title=Every"`
}

func (p Params) Validate() error {
	if strings.TrimSpace(p.Connection) == "" {
		return errors.New("connection is required: the server to read")
	}
	_, err := p.every()
	return err
}

func (p Params) every() (time.Duration, error) {
	if p.Every == "" {
		return defaultEvery, nil
	}
	every, err := time.ParseDuration(p.Every)
	if err != nil {
		return 0, fmt.Errorf("every %q is not a duration such as 10s", p.Every)
	}
	if every < MinEvery {
		return 0, fmt.Errorf("every %s is shorter than %s", every, MinEvery)
	}
	return every, nil
}

// The records a capture holds.
const (
	// RecordMetrics is what the server, or one of its databases, measured at
	// one reading. A database idle since the last reading has no record.
	RecordMetrics = "metrics"
	// RecordRequest is one request, kept as the last reading that saw it did.
	RecordRequest = "request"
)

// Record is one reading of a server or database, or one request seen running.
type Record struct {
	Key       string    `json:"key" pretty:"hide" filter:"exact"`
	Record    string    `json:"record" filter:"terms"`
	SampledAt time.Time `json:"sampledAt" pretty:"label=Sampled" sort:"sampledAt"`
	Engine    string    `json:"engine" filter:"terms"`
	// Database is empty for the whole server.
	Database string `json:"database,omitempty" filter:"terms"`
	// Metrics are named as sqlactivity names them; rates are per second.
	Metrics map[string]float64 `json:"metrics,omitempty" filter:"none"`

	Request     string    `json:"request,omitempty" filter:"exact"`
	State       string    `json:"state,omitempty" filter:"terms"`
	Wait        string    `json:"wait,omitempty" filter:"terms"`
	BlockedBy   string    `json:"blockedBy,omitempty" pretty:"label=Blocked by" filter:"exact"`
	User        string    `json:"user,omitempty" filter:"terms"`
	Application string    `json:"application,omitempty" filter:"terms"`
	Client      string    `json:"client,omitempty" filter:"terms"`
	StartedAt   time.Time `json:"startedAt,omitzero" pretty:"label=Started" sort:"startedAt"`
	ElapsedMs   float64   `json:"elapsedMs,omitempty" pretty:"label=Elapsed,type=duration,unit=ms" sort:"elapsedMs"`
	CPUMs       *float64  `json:"cpuMs,omitempty" pretty:"label=CPU,type=duration,unit=ms" sort:"cpuMs"`
	MemoryBytes *int64    `json:"memoryBytes,omitempty" pretty:"label=Memory,type=bytes" sort:"memoryBytes"`
	Reads       *int64    `json:"reads,omitempty" sort:"reads"`
	Statement   string    `json:"statement,omitempty" filter:"text"`
	tracing.Truncation
}

// Progress is what a capture reports of its readings.
type Progress struct {
	Readings int `json:"readings"`
	// Problem is why the latest reading failed, empty once one succeeds.
	Problem string `json:"problem,omitempty"`
	// Unavailable are the metrics the login cannot read.
	Unavailable []string `json:"unavailable,omitempty"`
}

type activity struct {
	open func(dbcontext.Context, string) (server, error)
}

func (activity) Params() Params { return Params{Every: defaultEvery.String()} }

func (activity) Schema() recordresults.ResultType[Record] {
	return recordresults.ResultType[Record]{
		Title: "Server activity", TimeColumn: "sampledAt", KeyColumn: "key", OnConflict: recordstore.OnConflictReplace,
	}
}

type captureKey struct{}

type capture struct {
	server   server
	progress Progress
}

// Prepare takes the first reading, so a server that cannot be read refuses the
// start rather than ending the capture.
func (a activity) Prepare(ctx dbcontext.Context, params Params, records tracing.Emitter[Record]) (dbcontext.Context, func() error, error) {
	opened, err := a.open(ctx, params.Connection)
	if err != nil {
		return ctx, nil, err
	}
	run := &capture{server: opened}
	if err := run.read(ctx, records); err != nil {
		return ctx, nil, errors.Join(err, opened.close())
	}
	return ctx.WithValue(captureKey{}, run), opened.close, nil
}

func (activity) Handle(ctx dbcontext.Context, params Params, records tracing.Emitter[Record], _ tracing.Records[Record]) error {
	every, err := params.every()
	if err != nil {
		return err
	}
	run := ctx.Value(captureKey{}).(*capture)
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	failures := 0
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		err := run.read(ctx, records)
		if ctx.Err() != nil {
			return nil
		}
		if err == nil {
			failures = 0
			continue
		}
		if failures++; failures >= maxFailures {
			return fmt.Errorf("%d readings in a row failed: %w", failures, err)
		}
		run.progress.Problem = err.Error()
		records.Report(run.progress)
	}
}

func (c *capture) read(ctx context.Context, records tracing.Emitter[Record]) error {
	readCtx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	read, err := c.server.read(readCtx)
	if err != nil {
		return err
	}
	for _, record := range read.records {
		if err := records.Emit(ctx, record); err != nil {
			return err
		}
	}
	c.progress = Progress{Readings: c.progress.Readings + 1, Unavailable: read.unavailable}
	records.Report(c.progress)
	return nil
}

func newKind(open func(dbcontext.Context, string) (server, error)) *tracing.Handler[Params, Record] {
	return tracing.NewHandler[Params, Record](activity{open: open}, tracing.Capabilities{Live: true}).
		WithTruncation(maxText).WithSecretMasking("key")
}

// Kind is the server_activity kind, its statements masked and cut as they are
// stored.
func Kind() *tracing.Handler[Params, Record] { return newKind(openServer) }
