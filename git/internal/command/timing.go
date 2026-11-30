package command

import (
	"context"
	"os"
	"strings"
	"time"

	rpchttp "github.com/flanksource/clicky/rpc/http"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

func StartTiming(ctx context.Context, operation string) func(error, string, *os.ProcessState) {
	started := time.Now()
	_, span := otel.Tracer("github.com/flanksource/commons-db/git").Start(ctx, "git", trace.WithSpanKind(trace.SpanKindInternal), trace.WithAttributes(attribute.String("git.operation", operation)))
	return func(err error, subcommand string, state *os.ProcessState) {
		elapsed := time.Since(started)
		failed := int64(0)
		if err != nil {
			failed = 1
		}
		usage := rusageCounters(state)
		endSpan(span, err, subcommand, usage)
		counters := append([]rpchttp.TimingCounter{{Name: "ops", Value: 1}, {Name: operation, Value: 1}, {Name: "errors", Value: failed}}, usage...)
		rpchttp.AddTiming(ctx, rpchttp.TimingMetric{Name: "git", Duration: elapsed, Counters: counters})
		if subcommand != "" {
			rpchttp.AddTiming(ctx, rpchttp.TimingMetric{Name: "git_" + strings.ReplaceAll(subcommand, "-", "_"), Duration: elapsed, Counters: append([]rpchttp.TimingCounter{{Name: "ops", Value: 1}, {Name: "errors", Value: failed}}, usage...)})
		}
	}
}

func endSpan(span trace.Span, err error, subcommand string, usage []rpchttp.TimingCounter) {
	if subcommand != "" {
		span.SetName("git " + subcommand)
		span.SetAttributes(attribute.String("git.subcommand", subcommand))
	}
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
	for _, counter := range usage {
		span.SetAttributes(attribute.Int64("git."+counter.Name, counter.Value))
	}
	span.End()
}

func subcommand(args []string) string {
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "-c" || arg == "-C":
			i++
		case !strings.HasPrefix(arg, "-"):
			return arg
		}
	}
	return ""
}
