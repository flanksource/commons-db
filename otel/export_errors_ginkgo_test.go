package otel

import (
	"errors"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Trace export error handler", func() {
	var handler *traceExportErrorHandler
	var reports []error
	var timers []func()

	BeforeEach(func() {
		reports = nil
		timers = nil
		var reportMu sync.Mutex
		handler = NewTraceExportErrorHandler(func(err error) {
			reportMu.Lock()
			defer reportMu.Unlock()
			reports = append(reports, err)
		}).(*traceExportErrorHandler)
		handler.after = func(delay time.Duration, run func()) {
			Expect(delay).To(Equal(time.Minute))
			timers = append(timers, run)
		}
	})

	It("reports the first failure immediately and counts concurrent repeats in the next report", func() {
		failure := errors.New("traces export: connection refused")
		handler.Handle(failure)
		Expect(reports).To(HaveExactElements(MatchError("traces export: connection refused (count=1)")))
		Expect(reports[0]).To(MatchError(failure))

		const repeats = 12
		var group sync.WaitGroup
		for range repeats {
			group.Go(func() { handler.Handle(errors.New(failure.Error())) })
		}
		group.Wait()
		Expect(reports).To(HaveLen(1))
		Expect(timers).To(HaveLen(1))
		timers[0]()
		Expect(reports).To(HaveLen(2))
		Expect(reports[1]).To(MatchError("traces export: connection refused (count=12)"))

		Expect(timers).To(HaveLen(2))
		timers[1]()
		Expect(reports).To(HaveLen(2))
		Expect(timers).To(HaveLen(2))
		handler.Handle(failure)
		Expect(reports[2]).To(MatchError("traces export: connection refused (count=1)"))
	})

	It("tracks distinct export failures independently and forwards other errors immediately", func() {
		refused := errors.New("traces export: connection refused")
		timeout := errors.New("traces export: timeout")
		other := errors.New("could not create span metric")
		handler.Handle(refused)
		handler.Handle(refused)
		handler.Handle(timeout)
		handler.Handle(other)
		handler.Handle(other)
		Expect(reports).To(HaveExactElements(
			MatchError("traces export: connection refused (count=1)"),
			MatchError("traces export: timeout (count=1)"),
			BeIdenticalTo(other), BeIdenticalTo(other),
		))
		Expect(timers).To(HaveLen(2))
		timers[0]()
		Expect(reports[4]).To(MatchError("traces export: connection refused (count=1)"))
	})
})
