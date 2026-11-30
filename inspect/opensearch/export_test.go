package opensearchinspect

import (
	"sync/atomic"
	"time"
)

// clockOffset moves the inspection caches' clock forward, so a spec can step
// past a freshness window without waiting it out.
var clockOffset atomic.Int64

func init() {
	clock = func() time.Time { return time.Now().Add(time.Duration(clockOffset.Load())) }
}

func advanceClock(by time.Duration) {
	clockOffset.Add(int64(by))
}
