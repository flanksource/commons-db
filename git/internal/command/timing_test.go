package command

import (
	"context"
	"errors"
	"testing"

	rpchttp "github.com/flanksource/clicky/rpc/http"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestCommandTiming(t *testing.T) { RegisterFailHandler(Fail); RunSpecs(t, "Git command timing") }

var _ = Describe("raw command timing", func() {
	It("accounts for each raw subprocess exactly once, including failures", func() {
		ctx, timings := rpchttp.WithTimings(context.Background())
		_, err := Run(ctx, Options{Args: []string{"version"}})
		Expect(err).NotTo(HaveOccurred())
		_, err = Run(ctx, Options{Args: []string{"rev-parse", "--not-a-real-option"}, Directory: GinkgoT().TempDir()})
		Expect(err).To(HaveOccurred())
		ops, _ := timings.Counter("git", "commands")
		failures, _ := timings.Counter("git", "errors")
		Expect([]int64{ops, failures}).To(Equal([]int64{2, 1}))
	})

	It("records a failed subcommand as an errored span named after it", func() {
		previous := otel.GetTracerProvider()
		DeferCleanup(otel.SetTracerProvider, previous)
		recorder := tracetest.NewSpanRecorder()
		otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)))
		failure := errors.New("exit status 128")
		StartTiming(context.Background(), "commands")(failure, "status", nil)
		Expect(recorder.Ended()).To(HaveLen(1))
		span := recorder.Ended()[0]
		Expect([]any{span.Name(), span.Status().Code, span.Status().Description, span.Attributes()}).To(Equal([]any{
			"git status", codes.Error, failure.Error(),
			[]attribute.KeyValue{attribute.String("git.operation", "commands"), attribute.String("git.subcommand", "status")},
		}))
	})
})
