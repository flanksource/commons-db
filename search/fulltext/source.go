package fulltext

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/flanksource/commons-db/search"
)

// Source searches one scope's docs of a kind. Load reads them in the background when they are older than MaxAge, so a
// search answers from the ones held, be it from the file of an earlier process, whose docs are always read again; only
// while there are none does it wait, up to Wait.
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
	at      time.Time     // when they were last read, maybe by an earlier process
	current bool          // whether this process read them
	running chan struct{} // closed when the read in progress ends
	failed  error         // why the last read failed
}

func (i *Index) loadOf(ctx context.Context, scope string, kind search.Kind) (*load, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	key := scope + "\x00" + string(kind)
	if i.loads[key] == nil {
		held := &load{}
		var at int64
		switch err := i.db.QueryRowContext(ctx, "SELECT at FROM reads WHERE scope = ? AND kind = ?", scope, kind).Scan(&at); {
		case err == nil:
			held.at = time.Unix(at, 0)
		case !errors.Is(err, sql.ErrNoRows):
			return nil, fmt.Errorf("read the full-text index: %w", err)
		}
		i.loads[key] = held
	}
	return i.loads[key], nil
}

func (l *load) state() (at time.Time, failed error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.at, l.failed
}

// refresh starts a read of docs that are due. It says what a search is lacking when none were read yet or the last
// read failed, and fails when the first did.
func (s Source) refresh(ctx context.Context) (lacking, err error) {
	l, err := s.Index.loadOf(ctx, s.Scope, s.SourceKind)
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	first := l.at.IsZero()
	if l.running == nil && (!l.current || time.Since(l.at) >= s.MaxAge) {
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
		none := errors.Is(err, search.ErrUnsupported) // so what was read when there were some is gone too
		if none {
			docs = nil
		}
		if err == nil || none {
			err = errors.Join(err, s.Index.Sync(ctx, s.Scope, s.SourceKind, docs))
		}
		l.mu.Lock()
		defer l.mu.Unlock()
		if none {
			l.at = time.Time{}
		}
		if l.failed = err; err == nil {
			l.at, l.current = time.Now(), true
		}
		l.running = nil
		close(running)
	}()
	return nil
}
