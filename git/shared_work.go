package git

import (
	"context"
	"time"

	"golang.org/x/sync/singleflight"
)

// sharedWorkTimeout bounds work no caller waits for any more.
const sharedWorkTimeout = 30 * time.Minute

var sharedWork singleflight.Group

// finishShared runs work once for every concurrent caller of key and lets it
// finish when they leave: each caller stops waiting when its own ctx ends.
// Without it, a fetch longer than a request restarts from nothing on every
// retry and never completes.
func finishShared(ctx context.Context, key string, work func(context.Context) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	done := sharedWork.DoChan(key, func() (any, error) {
		background, cancel := context.WithTimeout(context.WithoutCancel(ctx), sharedWorkTimeout)
		defer cancel()
		return nil, work(background)
	})
	select {
	case result := <-done:
		return result.Err
	case <-ctx.Done():
		return ctx.Err()
	}
}
