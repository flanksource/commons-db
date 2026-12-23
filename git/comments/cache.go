package comments

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/flanksource/clicky/cache"
	"github.com/flanksource/clicky/cache/swr"
	"github.com/flanksource/commons-db/git"
	"github.com/maypok86/otter/v2"
)

// ReadCache shares immutable projections across requests, never repository credentials.
type ReadCache struct {
	states *otter.Cache[string, *branchState]
	now    func() time.Time
}

func NewReadCache(now func() time.Time) *ReadCache {
	return &ReadCache{now: now, states: otter.Must(&otter.Options[string, *branchState]{MaximumSize: 32})}
}

type branchState struct {
	mu         sync.Mutex
	current    atomic.Pointer[snapshot]
	refreshing atomic.Bool
	heads      *swr.Cache[string]
	scope      swr.Scope
}

func (o Options) state() (*branchState, error) {
	if o.Reads == nil {
		return &branchState{}, nil
	}
	key := digest(o.Namespace + "\x00" + o.Repository.CacheKey() + "\x00" + o.Branch)
	var err error
	state, _ := o.Reads.states.ComputeIfAbsent(key, func() (*branchState, bool) {
		s := &branchState{scope: swr.Scope{Prefix: "git:comments:v1", Group: key}}
		s.heads, err = swr.New[string](swr.Config{
			Shared: cache.NewMemory().(cache.ConditionalStore), Now: o.Reads.now,
			Policy: swr.Policy{FreshFor: 5 * time.Second, MaxFreshFor: 5 * time.Second, StaleFor: time.Minute, MaxLocalAge: 2 * time.Minute, MaxSharedAge: 2 * time.Minute},
		})
		return s, err != nil
	})
	return state, err
}

func (s *stream) read(ctx context.Context) (*snapshot, error) {
	if s.heads == nil {
		return s.latest(ctx)
	}
	values, err := s.heads.Lookup(ctx, s.scope, []string{"tip"})
	if err != nil {
		return nil, err
	}
	v, ok := values["tip"]
	current := s.current.Load()
	if !ok || current == nil || current.sha != v.Data {
		return s.refresh(ctx)
	}
	if v.State == swr.Stale && s.refreshing.CompareAndSwap(false, true) {
		go func() {
			defer s.refreshing.Store(false)
			bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			if _, err := s.refresh(bg); err != nil {
				slog.Warn("Git discussion refresh failed", "scope", s.scope.Group, "error", err)
			}
		}()
	}
	return current, nil
}

func (s *stream) refresh(ctx context.Context) (*snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next, err := s.resolve(ctx)
	if err != nil {
		return nil, err
	}
	return next, s.observe(ctx, next)
}

func (s *stream) observe(ctx context.Context, next *snapshot) error {
	if s.heads == nil {
		return nil
	}
	return s.heads.Revalidate(ctx, s.scope, swr.Refresh[string]{IDs: []string{"tip"}, Load: func(context.Context, map[string]string) (map[string]swr.Loaded[string], error) {
		return map[string]swr.Loaded[string]{"tip": {Revision: "git:" + next.sha, Data: next.sha}}, nil
	}})
}

// The log verifies ancestry. The NUL-delimited tree diff preserves literal
// paths and reports attachment presence without fetching their bodies.
func (s *stream) advance(ctx context.Context, base *snapshot, head string) (*snapshot, error) {
	commits, err := s.Cache.Log(ctx, s.Repository, git.LogOptions{Base: base.sha, Head: head})
	if err != nil {
		return nil, err
	}
	parent := base.sha
	for _, commit := range commits {
		if len(commit.Parents) != 1 || commit.Parents[0] != parent {
			return nil, fmt.Errorf("non-linear comment log at %s", commit.SHA)
		}
		parent = commit.SHA
	}
	if parent != head {
		return nil, fmt.Errorf("comment branch history changed at %s", head)
	}
	next := &snapshot{sha: head, files: maps.Clone(base.files)}
	changes, err := s.Cache.Changes(ctx, git.ChangesOptions{Repository: s.Repository, Base: base.sha, Head: head})
	if err != nil {
		return nil, err
	}
	touched := map[string]bool{}
	for _, change := range changes {
		switch {
		case change.NewObject == "":
			delete(next.files, change.Path)
		case strings.Contains(change.Path, "/attachments/"):
			next.files[change.Path] = nil
		default:
			touched[change.Path] = true
		}
	}
	return s.readFiles(ctx, next, touched)
}
