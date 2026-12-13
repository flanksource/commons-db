package otel

import (
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	api "go.opentelemetry.io/otel"
)

// TraceExportErrorOptions configures NewTraceExportErrorHandler.
type TraceExportErrorOptions struct {
	// CollectorURL decides the level of trace export errors: Debug for a
	// loopback collector, which is commonly just not running, Warn otherwise.
	CollectorURL string
	Debug        func(error)
	Warn         func(error)
}

// NewTraceExportErrorHandler reports identical OTLP trace export errors at most
// once per minute, with the number of occurrences since the previous report.
// Other errors are passed directly to Warn. Reporters may be called concurrently.
func NewTraceExportErrorHandler(options TraceExportErrorOptions) api.ErrorHandler {
	exportReport := options.Warn
	if isLocalCollector(options.CollectorURL) {
		exportReport = options.Debug
	}
	return &traceExportErrorHandler{
		report: exportReport,
		other:  options.Warn,
		after: func(delay time.Duration, run func()) {
			time.AfterFunc(delay, run)
		},
		pending: make(map[string]int),
	}
}

// isLocalCollector reports whether collectorURL, an http(s):// URL or a bare
// host:port, points at localhost or a loopback address.
func isLocalCollector(collectorURL string) bool {
	host := collectorURL
	if strings.Contains(collectorURL, "://") {
		u, err := url.Parse(collectorURL)
		if err != nil {
			return false
		}
		host = u.Host
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

type traceExportErrorHandler struct {
	report  func(error)
	other   func(error)
	after   func(time.Duration, func())
	mu      sync.Mutex
	pending map[string]int
}

func (h *traceExportErrorHandler) Handle(err error) {
	message := err.Error()
	if !strings.HasPrefix(message, "traces export: ") {
		h.other(err)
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
