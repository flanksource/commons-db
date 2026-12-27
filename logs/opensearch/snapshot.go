package opensearch

import (
	stdcontext "context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/flanksource/commons-db/context"
)

// SnapshotRefusedError is a scroll or point-in-time the cluster did not open on
// every shard. Either holds a search context per shard of the index, matching
// or not, and a node allows only so many (300 for points in time and 500 for
// scrolls by default). A read by sort keys holds none, so it can go on where a
// snapshot cannot.
type SnapshotRefusedError struct {
	// Operation is what was asked for, as "open scroll".
	Operation string
	// Shards is how many opened; zero when the cluster refused outright.
	Shards ShardsInfo
	// Cause is the cluster's refusal, when it gave one.
	Cause error
}

func (e *SnapshotRefusedError) Error() string {
	if e.Cause != nil {
		return e.Cause.Error()
	}
	return fmt.Sprintf("OpenSearch could %s on only %d of %d shards", e.Operation, e.Shards.Successful, e.Shards.Total)
}

func (e *SnapshotRefusedError) Unwrap() error { return e.Cause }

// Complete reports an answer that leaves out part of the index.
func (r Response) Complete() error {
	if r.TimedOut {
		return errors.New("the OpenSearch search timed out")
	}
	if r.Shards.Failed > 0 {
		return fmt.Errorf("OpenSearch answered from only %d of %d shards", r.Shards.Successful, r.Shards.Total)
	}
	return nil
}

// outOfContexts reports a refusal to hold more search contexts. They are freed
// by whoever holds them, not by waiting out a busy moment.
func (e *OpenSearchError) outOfContexts() bool {
	full := func(reason string) bool {
		return strings.Contains(reason, "Trying to create too many") && strings.Contains(reason, "contexts")
	}
	for _, cause := range e.Causes {
		if full(cause.Reason) {
			return true
		}
	}
	return full(e.Reason)
}

func snapshotRefusal(operation string, err error) error {
	var response *OpenSearchError
	if errors.As(err, &response) && response.outOfContexts() {
		return &SnapshotRefusedError{Operation: operation, Cause: err}
	}
	return err
}

// refusePartial releases a snapshot that opened on some shards only.
func refusePartial(ctx context.Context, refused *SnapshotRefusedError, release func(context.Context) error) error {
	cleanup, cancel := stdcontext.WithTimeout(stdcontext.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return errors.Join(refused, release(ctx.Wrap(cleanup)))
}
