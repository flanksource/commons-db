package tracequery

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"time"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/google/uuid"
	gocache "github.com/patrickmn/go-cache"
)

const cursorTTL = 5 * time.Minute

var errExpired = errors.New("trace search expired; refresh the search")
var continuations = gocache.New(cursorTTL, time.Minute)

type continuation struct {
	mu        sync.Mutex
	request   Request
	owner     [sha256.Size]byte
	scan      *snapshot
	position  position
	remaining []Summary
	replay    *SearchResult
}

func (s Service) resolveSnapshot(ctx context.Context, r Request) (*snapshot, error) {
	if s.Read != nil {
		return nil, nil
	}
	source, err := s.source(ctx, r)
	if err != nil {
		return nil, err
	}
	return source.snapshot(r)
}

func (scan *snapshot) owner(ctx context.Context, r Request) ([sha256.Size]byte, error) {
	c := dbcontext.NewContext(ctx)
	var scope []any
	if scan != nil {
		c = scan.source.ctx
		scope = []any{scan.source.profile, scan.search.Index, scan.filters, scan.window}
	}
	key, err := json.Marshal([]any{c.Subject(), c.ConnectionCacheScope(), scope, r.Source, r.Run})
	return sha256.Sum256(key), err
}

func (s Service) begin(ctx context.Context, r Request) (SearchResult, error) {
	cursor := &continuation{request: r, position: position{seen: map[string]bool{}}}
	scan, err := s.resolveSnapshot(ctx, r)
	if err != nil {
		return SearchResult{}, err
	}
	cursor.owner, err = scan.owner(ctx, r)
	if err != nil {
		return SearchResult{}, err
	}
	if scan == nil {
		all := r
		all.all = true
		result, err := s.searchWindow(ctx, all)
		if err != nil || len(result.Traces) <= r.limit() {
			return result, err
		}
		cursor.remaining = result.Traces
	} else {
		cursor.scan = scan
	}
	return cursor.next(ctx)
}

func (s Service) resume(ctx context.Context, r Request) (SearchResult, error) {
	entry, ok := continuations.Get(r.ContinuationToken)
	if !ok {
		return SearchResult{}, errExpired
	}
	cursor := entry.(*continuation)
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	if r.Source != cursor.request.Source {
		return SearchResult{}, errors.New("trace cursor belongs to another source")
	}
	tokenOnly := Request{Source: r.Source, ContinuationToken: r.ContinuationToken}
	if !reflect.DeepEqual(r, tokenOnly) {
		return SearchResult{}, fmt.Errorf("continuationToken cannot be combined with search parameters")
	}
	scan, err := s.resolveSnapshot(ctx, cursor.request)
	if err != nil {
		return SearchResult{}, err
	}
	owner, err := scan.owner(ctx, cursor.request)
	if err != nil {
		return SearchResult{}, err
	}
	if owner != cursor.owner {
		return SearchResult{}, errors.New("trace cursor belongs to another profile")
	}
	if cursor.replay != nil {
		return *cursor.replay, nil
	}
	result, err := cursor.next(ctx)
	if err != nil {
		return SearchResult{}, err
	}
	cursor.replay = &result
	cursor.scan = nil
	cursor.remaining = nil
	cursor.position = position{}
	return result, nil
}

func (c *continuation) next(ctx context.Context) (SearchResult, error) {
	r := c.request
	next := &continuation{request: r, owner: c.owner, scan: c.scan, position: c.position}
	var result SearchResult
	more := false
	if c.scan != nil {
		c.scan.source.ctx = c.scan.source.ctx.Wrap(ctx)
		var err error
		result, err = c.scan.batch(r, &next.position)
		if err != nil {
			// Restore only the keys discovered by this attempt so the token is retryable.
			for _, id := range next.position.added {
				delete(c.position.seen, id)
			}
			return SearchResult{}, err
		}
		next.position.added = nil
		more = !next.position.done || len(next.position.pending) > 0
	} else {
		n := min(r.limit(), len(c.remaining))
		result = SearchResult{Traces: c.remaining[:n:n], AsOf: r.AsOf, Total: c.position.emitted + len(c.remaining)}
		next.position.emitted += n
		next.remaining = c.remaining[n:]
		more = len(next.remaining) > 0
	}
	if more {
		result.NextToken = uuid.NewString()
		continuations.SetDefault(result.NextToken, next)
	}
	return result, nil
}
