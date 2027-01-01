package chunklog

import (
	"context"
	"time"

	"github.com/flanksource/commons/logger"
)

const (
	// DefaultRetryFor is how long a follower outlasts a store that fails.
	DefaultRetryFor = 5 * time.Minute

	minRetryWait = 50 * time.Millisecond
	maxRetryWait = 5 * time.Second
)

// Retry carries a follower over a store that fails for a while: a tail, a live
// store or a poll would otherwise end at the first failed request.
type Retry struct {
	// Name says in the log who is retrying.
	Name string
	// For is how long failures may go on without a success; 0 is DefaultRetryFor.
	For time.Duration

	since time.Time
	wait  time.Duration
}

// Succeeded ends a run of failures.
func (r *Retry) Succeeded() { r.since, r.wait = time.Time{}, 0 }

// Wait logs err and sleeps before the next attempt, longer each time. It returns
// err once failures went on for too long, and nil otherwise, also when ctx ends.
func (r *Retry) Wait(ctx context.Context, err error) error {
	limit := r.For
	if limit == 0 {
		limit = DefaultRetryFor
	}
	if r.since.IsZero() {
		r.since = time.Now()
	}
	if time.Since(r.since) >= limit {
		return err
	}
	r.wait = min(max(r.wait*2, minRetryWait), maxRetryWait)
	logger.Warnf("%s: trying again in %s: %v", r.Name, r.wait, err)
	timer := time.NewTimer(r.wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
	return nil
}
