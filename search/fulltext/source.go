package fulltext

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/flanksource/commons-db/search"
)

// Source searches one scope's docs of a kind. Load reads them in the background when they are older than MaxAge, so a
// search answers from the ones held; only while there are none does it wait, up to Wait.
type Source struct {
	Index      *Index
	SourceName string
	SourceKind search.Kind
	Scope      string
	Load       func(context.Context) ([]Doc, error)
	// Detach is the context of a Load that outlives its search, and what to call once it ends; nil only keeps the
	// search's from being cancelled.
	Detach func(context.Context) (context.Context, func(), error)
	MaxAge time.Duration
	Wait   time.Duration
}

var _ search.Ranked = Source{}

func (s Source) Name() string      { return s.SourceName }
func (s Source) Kind() search.Kind { return s.SourceKind }
func (Source) Ranked() bool        { return true }

func (s Source) Search(ctx context.Context, query search.Query) ([]search.Hit, error) {
	lacking, err := s.refresh(ctx)
	if err != nil {
		return nil, err
	}
	hits, err := s.Index.Search(ctx, Query{Scope: s.Scope, Kind: s.SourceKind, Text: query.Text, Limit: query.Limit})
	if lacking == nil {
		return hits, err
	}
	var degraded *search.Degraded
	if err != nil && !errors.As(err, &degraded) {
		return nil, err
	}
	return hits, &search.Degraded{Err: errors.Join(lacking, err)}
}

// load is the reading of a scope's docs of a kind.
type load struct {
	mu      sync.Mutex
	at      time.Time     // when they were last read
	running chan struct{} // closed when the read in progress ends
	failed  error         // why the last read failed
}

func (i *Index) loadOf(scope string, kind search.Kind) *load {
	i.mu.Lock()
	defer i.mu.Unlock()
	key := scope + "\x00" + string(kind)
	if i.loads[key] == nil {
		i.loads[key] = &load{}
	}
	return i.loads[key]
}

func (l *load) state() (at time.Time, failed error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.at, l.failed
}

// refresh starts a read of docs that are due. It says what a search is lacking when none were read yet or the last
// read failed, and fails when the first did.
func (s Source) refresh(ctx context.Context) (lacking, err error) {
	l := s.Index.loadOf(s.Scope, s.SourceKind)
	l.mu.Lock()
	first := l.at.IsZero()
	if l.running == nil && (first || time.Since(l.at) >= s.MaxAge) {
		if err := s.start(ctx, l); err != nil {
			l.mu.Unlock()
			return nil, err
		}
	}
	running := l.running
	l.mu.Unlock()
	if first && running != nil {
		wait := time.NewTimer(s.Wait)
		defer wait.Stop()
		select {
		case <-running:
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-wait.C:
			return fmt.Errorf("the %ss are still being read: search again shortly", s.SourceKind), nil
		}
	}
	at, failed := l.state()
	switch {
	case failed == nil:
		return nil, nil
	case at.IsZero():
		return nil, failed
	}
	return fmt.Errorf("searched what was read %s ago: %w", time.Since(at).Round(time.Second), failed), nil
}

// start reads the docs in the background; the caller holds l.mu.
func (s Source) start(ctx context.Context, l *load) error {
	release := func() {}
	if s.Detach == nil {
		ctx = context.WithoutCancel(ctx)
	} else {
		var err error
		if ctx, release, err = s.Detach(ctx); err != nil {
			return err
		}
	}
	running := make(chan struct{})
	l.running = running
	go func() {
		defer release()
		docs, err := s.Load(ctx)
		if err == nil {
			err = s.Index.Sync(ctx, s.Scope, s.SourceKind, docs)
		}
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.failed = err; err == nil {
			l.at = time.Now()
		}
		l.running = nil
		close(running)
	}()
	return nil
}
