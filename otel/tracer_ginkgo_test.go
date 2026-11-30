package otel

import (
	"context"
	"errors"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	api "go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestTracer(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Tracer Suite")
}

type recordingProcessor struct {
	started, ended int
}

func (p *recordingProcessor) OnStart(context.Context, sdktrace.ReadWriteSpan) { p.started++ }
func (p *recordingProcessor) OnEnd(sdktrace.ReadOnlySpan)                     { p.ended++ }
func (p *recordingProcessor) Shutdown(context.Context) error                  { return nil }
func (p *recordingProcessor) ForceFlush(context.Context) error                { return nil }

var _ = Describe("Tracer", func() {
	It("calls registered processors for global spans", func() {
		previous := api.GetTracerProvider()
		DeferCleanup(api.SetTracerProvider, previous)
		processor := &recordingProcessor{}
		exporter := tracetest.NewInMemoryExporter()
		shutdown, err := (Tracer{ServiceName: "test", Exporter: exporter, SpanProcessors: []sdktrace.SpanProcessor{processor}}).Init()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(shutdown)
		_, span := api.Tracer("test").Start(context.Background(), "operation")
		span.End()
		Expect([]int{processor.started, processor.ended}).To(Equal([]int{1, 1}))
	})
	Describe("Start without a collector", func() {
		start := func(tracer Tracer) *tracetest.SpanRecorder {
			previous := api.GetTracerProvider()
			DeferCleanup(api.SetTracerProvider, previous)
			recorder := tracetest.NewSpanRecorder()
			tracer.SpanProcessors = []sdktrace.SpanProcessor{recorder}
			shutdown, err := tracer.Start(context.Background())
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(shutdown, context.Background())
			return recorder
		}

		It("installs the SDK provider and feeds ended spans to span processors", func() {
			recorder := start(Tracer{ServiceName: "test"})
			Expect(api.GetTracerProvider()).To(BeAssignableToTypeOf(&sdktrace.TracerProvider{}))
			_, span := api.Tracer("test").Start(context.Background(), "operation")
			span.End()
			Expect(recorder.Ended()).To(HaveLen(1))
			Expect(recorder.Ended()[0].Name()).To(Equal("operation"))
		})

		It("uses the configured root sampler", func() {
			start(Tracer{ServiceName: "test", Sampler: sdktrace.NeverSample()})
			_, span := api.Tracer("test").Start(context.Background(), "operation")
			defer span.End()
			Expect(span.IsRecording()).To(BeFalse())
		})
	})

	Describe("TracerFromEnv", func() {
		const (
			flagURL = "http://flag-collector:4318"
			envURL  = "http://env-collector:4318"
		)
		env := func(vars map[string]string) func(string) string {
			return func(k string) string { return vars[k] }
		}

		DescribeTable("resolves the tracer from the explicit collector and OTEL_* environment",
			func(collector string, vars map[string]string, want Tracer, wantOK bool) {
				tracer, ok, err := TracerFromEnv("captain", collector, env(vars))
				Expect(err).NotTo(HaveOccurred())
				Expect([]any{tracer, ok}).To(Equal([]any{want, wantOK}))
			},
			Entry("off when neither collector nor env is set", "", nil, Tracer{}, false),
			Entry("env endpoint with the default service name", "",
				map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": envURL},
				Tracer{ServiceName: "captain", CollectorURL: envURL}, true),
			Entry("collector overrides the env endpoint", flagURL,
				map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": envURL},
				Tracer{ServiceName: "captain", CollectorURL: flagURL}, true),
			Entry("service name and insecure from env", "collector:4317",
				map[string]string{"OTEL_SERVICE_NAME": "gavel", "OTEL_EXPORTER_OTLP_INSECURE": "true"},
				Tracer{ServiceName: "gavel", CollectorURL: "collector:4317", Insecure: true}, true),
		)

		It("rejects a malformed OTEL_EXPORTER_OTLP_INSECURE", func() {
			_, _, err := TracerFromEnv("captain", flagURL, env(map[string]string{"OTEL_EXPORTER_OTLP_INSECURE": "maybe"}))
			Expect(err).To(MatchError(ContainSubstring(`OTEL_EXPORTER_OTLP_INSECURE="maybe"`)))
		})
	})

	It("returns exporter and resource initialization errors", func() {
		failure := errors.New("initialization failed")
		for _, test := range []struct {
			name     string
			exporter func() (sdktrace.SpanExporter, error)
			resource func() (*resource.Resource, error)
		}{
			{"exporter", func() (sdktrace.SpanExporter, error) { return nil, failure }, func() (*resource.Resource, error) { return resource.Empty(), nil }},
			{"resource", func() (sdktrace.SpanExporter, error) { return tracetest.NewInMemoryExporter(), nil }, func() (*resource.Resource, error) { return nil, failure }},
		} {
			shutdown, err := (Tracer{}).init(test.exporter, test.resource)
			Expect(shutdown).To(BeNil())
			Expect(err).To(MatchError(ContainSubstring(test.name)))
			Expect(errors.Is(err, failure)).To(BeTrue())
		}
	})
})
