package providers

import (
	stdcontext "context"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
	opensearchgo "github.com/opensearch-project/opensearch-go/v2"

	"github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/logs/opensearch"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/searchactivity"
)

// openSearchDiagnoseInterval is how often a walk that outran AutoDiagnose is
// sampled until it ends.
const openSearchDiagnoseInterval = 2 * time.Second

// openSearchProgress is how far a walk has read, shared between the walk that
// records each page and the sampler that reports it.
type openSearchProgress struct {
	mu       sync.Mutex
	progress searchactivity.SearchProgress
}

// record counts one page and the total the index reported for it. A nil
// progress is a walk nobody samples.
func (p *openSearchProgress) record(raw opensearch.Response, rows int) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.progress.Pages++
	p.progress.RowsRead += int64(rows)
	if raw.Hits.Total.Relation != "" {
		total := raw.Hits.Total.Value
		p.progress.TotalHits, p.progress.TotalRelation = &total, raw.Hits.Total.Relation
	}
}

func (p *openSearchProgress) snapshot() searchactivity.SearchProgress {
	p.mu.Lock()
	defer p.mu.Unlock()
	progress := p.progress
	if progress.TotalHits != nil {
		total := *progress.TotalHits
		progress.TotalHits = &total
	}
	return progress
}

// startSession names the walk with an X-Opaque-Id every page carries, records
// it as the walk's server session and starts sampling it, when the run wants a
// session. stop ends the sampling and waits for it.
func (w openSearchWalk) startSession(ctx context.Context) (walk openSearchWalk, stop func(), err error) {
	if !w.diagnostics.WantsSession() {
		return w, func() {}, nil
	}
	if w.sampler == nil {
		return w, nil, fmt.Errorf("the opensearch walk of %q wants its server activity sampled but has no sampling client", w.index)
	}
	w.opaqueID = "commons-db-query-" + uuid.NewString()
	w.progress = &openSearchProgress{}
	session := query.ServerSession{Engine: searchactivity.EngineOpenSearch, QueryID: w.opaqueID, Database: w.index}
	w.diagnostics.RecordSession(session)
	stopDiagnose := w.startDiagnose(ctx, session)
	return w, func() {
		stopDiagnose()
		w.diagnostics.RecordSearchCompletion(searchactivity.Completion{QueryID: w.opaqueID, Progress: w.progress.snapshot().Derive()})
	}, nil
}

// startDiagnose samples the walk on its own client once it has run
// AutoDiagnoseAfter (at once when negative) and every
// openSearchDiagnoseInterval after, until the returned stop.
func (w openSearchWalk) startDiagnose(ctx context.Context, session query.ServerSession) (stop func()) {
	after := w.diagnostics.AutoDiagnoseAfter()
	if after == 0 {
		return func() {}
	}
	sampling, cancel := stdcontext.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.sampleSearch(sampling, session, max(after, 0))
	}()
	return func() {
		cancel()
		<-done
	}
}

// sampleSearch samples until ctx ends or a sample fails. A failure stops the
// sampling and fails the diagnostics, never the walk. The first sample names
// the cluster, which is recorded as the session's server.
func (w openSearchWalk) sampleSearch(ctx stdcontext.Context, session query.ServerSession, after time.Duration) {
	wait := time.NewTimer(after)
	defer wait.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-wait.C:
		}
		sample, err := searchactivity.Read(ctx, w.sampler, searchactivity.Filter{OpaqueID: session.QueryID, Progress: w.progress.snapshot()})
		if err != nil {
			if ctx.Err() == nil {
				w.diagnostics.RecordSampleError(fmt.Errorf("sample opensearch search %s: %w", session.QueryID, err))
			}
			return
		}
		if session.Server == "" && sample.Cluster != "" {
			session.Server = sample.Cluster
			w.diagnostics.RecordSession(session)
		}
		w.diagnostics.RecordSample(sample)
		wait.Reset(openSearchDiagnoseInterval)
	}
}

// openSearchSampler is the client a walk's sampler reads the cluster with,
// when the run wants a session. It is built on transport, the connection's
// transport before diagnostics wrap it: a diagnosed transport records the
// first exchange after a request is described, and a sampler read landing
// there would be recorded as the search.
func openSearchSampler(ctx context.Context, req query.ProviderRequest, backend opensearch.Backend, transport http.RoundTripper) (*opensearchgo.Client, error) {
	if !req.Diagnostics.WantsSession() {
		return nil, nil
	}
	return opensearch.NewClient(ctx, backend, transport)
}
