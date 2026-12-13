package otel

import (
	"errors"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	localCollector  = "http://localhost:8080"
	remoteCollector = "https://otel.example.com"
)

var _ = Describe("Trace export error handler", func() {
	var handler *traceExportErrorHandler
	var debugs, warns []error
	var timers []func()

	newHandler := func(collectorURL string) {
		debugs, warns, timers = nil, nil, nil
		var reportMu sync.Mutex
		record := func(into *[]error) func(error) {
			return func(err error) {
				reportMu.Lock()
				defer reportMu.Unlock()
				*into = append(*into, err)
			}
		}
		handler = NewTraceExportErrorHandler(TraceExportErrorOptions{
			CollectorURL: collectorURL,
			Debug:        record(&debugs),
			Warn:         record(&warns),
		}).(*traceExportErrorHandler)
		handler.after = func(delay time.Duration, run func()) {
			Expect(delay).To(Equal(time.Minute))
			timers = append(timers, run)
		}
	}

	DescribeTable("classifies collector locality",
		func(collectorURL string, local bool) {
			Expect(isLocalCollector(collectorURL)).To(Equal(local))
		},
		Entry("http localhost", "http://localhost:8080", true),
		Entry("http IPv4 loopback with path", "http://127.0.0.1:4318/v1/traces", true),
		Entry("http IPv6 loopback", "http://[::1]:4318", true),
		Entry("grpc localhost", "localhost:4317", true),
		Entry("grpc *.localhost", "otel.localhost:4317", true),
		Entry("https remote host", "https://otel.example.com", false),
		Entry("grpc service name", "collector:4317", false),
		Entry("grpc private IP", "10.0.0.5:4317", false),
	)

	It("reports a local collector's first failure at debug and counts concurrent repeats in the next report", func() {
		newHandler(localCollector)
		failure := errors.New("traces export: connection refused")
		handler.Handle(failure)
		Expect(debugs).To(HaveExactElements(MatchError("traces export: connection refused (count=1)")))
		Expect(debugs[0]).To(MatchError(failure))

		const repeats = 12
		var group sync.WaitGroup
		for range repeats {
			group.Go(func() { handler.Handle(errors.New(failure.Error())) })
		}
		group.Wait()
		Expect(debugs).To(HaveLen(1))
		Expect(timers).To(HaveLen(1))
		timers[0]()
		Expect(debugs).To(HaveLen(2))
		Expect(debugs[1]).To(MatchError("traces export: connection refused (count=12)"))

		Expect(timers).To(HaveLen(2))
		timers[1]()
		Expect(debugs).To(HaveLen(2))
		Expect(timers).To(HaveLen(2))
		handler.Handle(failure)
		Expect(debugs[2]).To(MatchError("traces export: connection refused (count=1)"))
		Expect(warns).To(BeEmpty())
	})

	It("reports a remote collector's export failures at warn, rate limited", func() {
		newHandler(remoteCollector)
		failure := errors.New("traces export: connection refused")
		handler.Handle(failure)
		handler.Handle(failure)
		handler.Handle(failure)
		Expect(warns).To(HaveExactElements(MatchError("traces export: connection refused (count=1)")))
		timers[0]()
		Expect(warns).To(HaveExactElements(
			MatchError("traces export: connection refused (count=1)"),
			MatchError("traces export: connection refused (count=2)"),
		))
		Expect(debugs).To(BeEmpty())
	})

	It("tracks distinct export failures independently and forwards other errors to warn immediately", func() {
		newHandler(localCollector)
		refused := errors.New("traces export: connection refused")
		timeout := errors.New("traces export: timeout")
		other := errors.New("could not create span metric")
		handler.Handle(refused)
		handler.Handle(refused)
		handler.Handle(timeout)
		handler.Handle(other)
		handler.Handle(other)
		Expect(debugs).To(HaveExactElements(
			MatchError("traces export: connection refused (count=1)"),
			MatchError("traces export: timeout (count=1)"),
		))
		Expect(warns).To(HaveExactElements(BeIdenticalTo(other), BeIdenticalTo(other)))
		Expect(timers).To(HaveLen(2))
		timers[0]()
		Expect(debugs[2]).To(MatchError("traces export: connection refused (count=1)"))
	})
})
