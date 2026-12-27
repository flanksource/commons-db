//go:build !wasm

package otel

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/flanksource/commons/logger"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"google.golang.org/grpc/credentials"
)

type Tracer struct {
	ServiceName    string
	CollectorURL   string
	Insecure       bool
	Samplers       map[string]sdktrace.Sampler
	SpanProcessors []sdktrace.SpanProcessor
	Exporter       sdktrace.SpanExporter
	// Sampler is the root sampler for spans no entry in Samplers matches; nil samples every span.
	Sampler sdktrace.Sampler
}

// TracerFromEnv resolves a Tracer from an explicit collector (e.g. a
// --otel-collector flag) or the standard OTEL_* environment. ok is false when
// no collector is configured.
func TracerFromEnv(service, collector string, getenv func(string) string) (tracer Tracer, ok bool, err error) {
	if collector == "" {
		collector = getenv("OTEL_EXPORTER_OTLP_ENDPOINT")
	}
	if collector == "" {
		return Tracer{}, false, nil
	}
	if name := getenv("OTEL_SERVICE_NAME"); name != "" {
		service = name
	}
	var insecure bool
	if v := getenv("OTEL_EXPORTER_OTLP_INSECURE"); v != "" {
		if insecure, err = strconv.ParseBool(v); err != nil {
			return Tracer{}, false, fmt.Errorf("OTEL_EXPORTER_OTLP_INSECURE=%q: %w", v, err)
		}
	}
	return Tracer{ServiceName: service, CollectorURL: collector, Insecure: insecure}, true, nil
}

func (tracer Tracer) providerOptions(resources *resource.Resource) []sdktrace.TracerProviderOption {
	root := tracer.Sampler
	if root == nil {
		root = sdktrace.AlwaysSample()
	}
	options := []sdktrace.TracerProviderOption{
		sdktrace.WithSampler(NewCustomSampler(root, tracer.Samplers)),
		sdktrace.WithResource(resources),
	}
	for _, processor := range tracer.SpanProcessors {
		options = append(options, sdktrace.WithSpanProcessor(processor))
	}
	return options
}

func (tracer Tracer) Sample(name string, perc float64) Tracer {
	tracer.Samplers[name] = NewCounterSampler(perc)
	return tracer
}

func (tracer Tracer) Init() (func(), error) {
	return tracer.init(tracer.newExporter, func() (*resource.Resource, error) {
		return resource.New(context.Background(), resource.WithAttributes(attribute.String("service.name", tracer.ServiceName)))
	})
}

func (tracer Tracer) newExporter() (sdktrace.SpanExporter, error) {
	if tracer.Exporter != nil {
		return tracer.Exporter, nil
	}
	var client otlptrace.Client
	if strings.HasPrefix(tracer.CollectorURL, "http") {
		client = otlptracehttp.NewClient(
			otlptracehttp.WithInsecure(),
			otlptracehttp.WithEndpoint(strings.ReplaceAll(tracer.CollectorURL, "https://", "")),
			otlptracehttp.WithCompression(otlptracehttp.GzipCompression),
			otlptracehttp.WithTLSClientConfig(&tls.Config{}))
	} else {
		var secureOption otlptracegrpc.Option

		if !tracer.Insecure {
			secureOption = otlptracegrpc.WithTLSCredentials(credentials.NewClientTLSFromCert(nil, ""))
		} else {
			secureOption = otlptracegrpc.WithInsecure()
		}

		client = otlptracegrpc.NewClient(
			secureOption,
			otlptracegrpc.WithEndpoint(tracer.CollectorURL),
		)
	}

	return otlptrace.New(context.Background(), client)
}

func (tracer Tracer) init(newExporter func() (sdktrace.SpanExporter, error), newResource func() (*resource.Resource, error)) (func(), error) {
	exporter, err := newExporter()
	if err != nil {
		return nil, fmt.Errorf("create opentelemetry exporter: %w", err)
	}
	resources, err := newResource()
	if err != nil {
		if shutdownErr := exporter.Shutdown(context.Background()); shutdownErr != nil {
			return nil, fmt.Errorf("create opentelemetry resource: %w; shutdown exporter: %w", err, shutdownErr)
		}
		return nil, fmt.Errorf("create opentelemetry resource: %w", err)
	}

	provider := sdktrace.NewTracerProvider(append(tracer.providerOptions(resources), sdktrace.WithBatcher(exporter))...)
	otel.SetTracerProvider(provider)
	tracer.installExportErrorHandler()

	// Register the TraceContext propagator globally.
	otel.SetTextMapPropagator(propagation.TraceContext{})

	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second*30)
		defer cancel()
		err := provider.Shutdown(ctx)
		if err != nil {
			logger.Errorf("%s", err)
		}
	}, nil
}

// Start installs the global SDK tracer provider and returns a shutdown that
// flushes buffered spans before closing the exporter. An empty CollectorURL
// installs the provider without an exporter, so only SpanProcessors see spans.
func (tracer Tracer) Start(ctx context.Context) (func(context.Context) error, error) {
	resources, err := resource.New(ctx,
		resource.WithAttributes(attribute.String("service.name", tracer.ServiceName)),
	)
	if err != nil {
		return nil, fmt.Errorf("could not set opentelemetry resources: %w", err)
	}
	options := tracer.providerOptions(resources)
	if tracer.CollectorURL != "" {
		client, err := tracer.client()
		if err != nil {
			return nil, err
		}
		exporter, err := otlptrace.New(ctx, client)
		if err != nil {
			return nil, fmt.Errorf("failed to create opentelemetry exporter: %w", err)
		}
		options = append(options, sdktrace.WithBatcher(exporter))
		tracer.installExportErrorHandler()
	}

	provider := sdktrace.NewTracerProvider(options...)
	otel.SetTracerProvider(provider)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	return provider.Shutdown, nil
}

var exportErrorHandlerOnce sync.Once

// installExportErrorHandler routes OpenTelemetry's global errors to the
// logger, once per process: trace export failures rate limited, at debug for
// a local collector and at warn for a remote one.
func (tracer Tracer) installExportErrorHandler() {
	exportErrorHandlerOnce.Do(func() {
		otel.SetErrorHandler(NewTraceExportErrorHandler(TraceExportErrorOptions{
			CollectorURL: tracer.CollectorURL,
			Debug:        func(err error) { logger.Debugf("%v", err) },
			Warn:         func(err error) { logger.Warnf("%v", err) },
		}))
	})
}

// client picks OTLP/HTTP for an http(s):// collector URL, whose scheme decides
// TLS, and OTLP/gRPC for a bare host:port, which uses TLS unless Insecure. A
// URL without a path is a base URL, as OTEL_EXPORTER_OTLP_ENDPOINT is, so
// spans go to its /v1/traces.
func (tracer Tracer) client() (otlptrace.Client, error) {
	if strings.HasPrefix(tracer.CollectorURL, "http") {
		u, err := url.Parse(tracer.CollectorURL)
		if err != nil {
			return nil, fmt.Errorf("invalid opentelemetry collector url %q: %w", tracer.CollectorURL, err)
		}
		if u.Path == "" || u.Path == "/" {
			u.Path = "/v1/traces"
		}
		return otlptracehttp.NewClient(
			otlptracehttp.WithEndpointURL(u.String()),
			otlptracehttp.WithCompression(otlptracehttp.GzipCompression),
		), nil
	}

	secureOption := otlptracegrpc.WithTLSCredentials(credentials.NewClientTLSFromCert(nil, ""))
	if tracer.Insecure {
		secureOption = otlptracegrpc.WithInsecure()
	}
	return otlptracegrpc.NewClient(secureOption, otlptracegrpc.WithEndpoint(tracer.CollectorURL)), nil
}
