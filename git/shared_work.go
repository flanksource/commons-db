package git

import (
	"context"
	"time"

	"golang.org/x/sync/singleflight"
)

// backgroundFetchTimeout bounds a fetch no caller waits for any more.
const backgroundFetchTimeout = 30 * time.Minute

var backgroundFetches singleflight.Group

type backgroundFetchKey struct{}

// WithBackgroundFetch lets a fetch that a read under ctx needs finish after
// ctx ends, shared by every such read of the same commits. git cannot resume a
// fetch, so without it one longer than a request restarts from nothing on each
// retry. Reads still return when their ctx ends. By default, ending ctx stops
// the fetch.
func WithBackgroundFetch(ctx context.Context) context.Context {
	return context.WithValue(ctx, backgroundFetchKey{}, true)
}

// runFetch runs fetch under ctx, or shared and detached from it when ctx is
// WithBackgroundFetch.
func runFetch(ctx context.Context, key string, fetch func(context.Context) error) error {
	if background, _ := ctx.Value(backgroundFetchKey{}).(bool); !background {
		return fetch(ctx)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	done := backgroundFetches.DoChan(key, func() (any, error) {
		detached, cancel := context.WithTimeout(context.WithoutCancel(ctx), backgroundFetchTimeout)
		defer cancel()
		return nil, fetch(detached)
	})
	select {
	case result := <-done:
		return result.Err
	case <-ctx.Done():
		return ctx.Err()
	}
}
