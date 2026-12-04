package otel

import (
	"fmt"
	"strings"
	"sync"
	"time"

	api "go.opentelemetry.io/otel"
)

// NewTraceExportErrorHandler reports identical OTLP trace export errors at most
// once per minute, with the number of occurrences since the previous report.
// Other errors are passed directly to report, which may be called concurrently.
func NewTraceExportErrorHandler(report func(error)) api.ErrorHandler {
	return &traceExportErrorHandler{
		report: report,
		after: func(delay time.Duration, run func()) {
			time.AfterFunc(delay, run)
		},
		pending: make(map[string]int),
	}
}

type traceExportErrorHandler struct {
	report  func(error)
	after   func(time.Duration, func())
	mu      sync.Mutex
	pending map[string]int
}

func (h *traceExportErrorHandler) Handle(err error) {
	message := err.Error()
	if !strings.HasPrefix(message, "traces export: ") {
		h.report(err)
		return
	}

	h.mu.Lock()
	if count, active := h.pending[message]; active {
		h.pending[message] = count + 1
		h.mu.Unlock()
		return
	}
	h.pending[message] = 0
	h.mu.Unlock()
	h.reportAndSchedule(err, 1)
}

func (h *traceExportErrorHandler) reportAndSchedule(err error, count int) {
	h.report(fmt.Errorf("%w (count=%d)", err, count))
	h.after(time.Minute, func() { h.reportPending(err) })
}

func (h *traceExportErrorHandler) reportPending(err error) {
	message := err.Error()
	h.mu.Lock()
	count := h.pending[message]
	if count == 0 {
		delete(h.pending, message)
		h.mu.Unlock()
		return
	}
	h.pending[message] = 0
	h.mu.Unlock()
	h.reportAndSchedule(err, count)
}
