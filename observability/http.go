package observability

import (
	netHTTP "net/http"

	"github.com/flanksource/commons/har"
	commonsHTTP "github.com/flanksource/commons/http"
	"github.com/flanksource/commons/http/middlewares"
	"github.com/flanksource/commons/logger"
	"github.com/flanksource/commons/logger/httpretty"
	"github.com/flanksource/commons/properties"

	"github.com/flanksource/commons-db/internal/secretheaders"
)

// observabilityContext is implemented by context types that drive per-feature
// HTTP/HAR observability (commons-db/context.Context implements it). The HAR
// helpers below take `any` and degrade gracefully when the context does not
// implement it, so they remain usable with only an explicit collector.
type observabilityContext interface {
	HARCollector() *har.Collector
	EffectiveHARCollector(feature string, explicit *har.Collector) *har.Collector
	EffectiveHARLevel(feature string) (logger.LogLevel, string)
	HTTPLoggingContent(feature string) (bool, bool)
}

func effectiveHARCollector(ctx any, feature string, explicit *har.Collector) *har.Collector {
	if c, ok := ctx.(observabilityContext); ok {
		return c.EffectiveHARCollector(feature, explicit)
	}
	return explicit
}

// ApplyHTTPObservability wraps a RoundTripper with HAR capture and HTTP logging
// for the given feature, honouring the context's effective levels.
func ApplyHTTPObservability(ctx any, feature string, base netHTTP.RoundTripper, explicit *har.Collector) netHTTP.RoundTripper {
	if base == nil {
		base = netHTTP.DefaultTransport
	}
	base = trafficMiddleware(feature)(base)
	if middleware := harCollectorMiddleware(ctx, feature, explicit); middleware != nil {
		base = middleware(base)
	}
	if c, ok := ctx.(observabilityContext); ok {
		headers, bodies := c.HTTPLoggingContent(feature)
		base = httpLoggerWithContent(base, headers, bodies)
	}
	return base
}

// ApplyHTTPClientObservability attaches HAR capture and HTTP logging to a
// commons HTTP client for the given feature. It returns a middleware suitable
// for reuse on derived (e.g. token) clients, or nil when nothing was attached.
// None of it sees the headers that the client's connection sets.
func ApplyHTTPClientObservability(ctx any, feature string, client *commonsHTTP.Client, explicit *har.Collector) middlewares.Middleware {
	if client == nil {
		return nil
	}
	client.Use(secretheaders.Hide(trafficMiddleware(feature)))

	var tokenTransport middlewares.Middleware
	level := logger.Info
	if c, ok := ctx.(observabilityContext); ok {
		level, _ = c.EffectiveHARLevel(feature)
	}
	if explicit != nil && level < logger.Debug {
		level = logger.Trace
	}

	if collector := effectiveHARCollector(ctx, feature, explicit); collector != nil && level >= logger.Debug {
		if level >= logger.Trace {
			client.HARCollector(collector)
		} else {
			middleware := collector.MetadataMiddleware()
			client.Use(secretheaders.Hide(middleware))
			tokenTransport = middleware
		}
	}

	if c, ok := ctx.(observabilityContext); ok {
		headers, bodies := c.HTTPLoggingContent(feature)
		if headers {
			logMiddleware := func(rt netHTTP.RoundTripper) netHTTP.RoundTripper {
				return httpLoggerWithContent(rt, headers, bodies)
			}
			client.Use(secretheaders.Hide(logMiddleware))
			if tokenTransport == nil {
				tokenTransport = logMiddleware
			} else {
				existing := tokenTransport
				tokenTransport = func(rt netHTTP.RoundTripper) netHTTP.RoundTripper {
					return logMiddleware(existing(rt))
				}
			}
		}
	}

	return tokenTransport
}

func harCollectorMiddleware(ctx any, feature string, explicit *har.Collector) middlewares.Middleware {
	level := logger.Info
	if c, ok := ctx.(observabilityContext); ok {
		level, _ = c.EffectiveHARLevel(feature)
	}
	if explicit != nil && level < logger.Debug {
		level = logger.Trace
	}

	collector := effectiveHARCollector(ctx, feature, explicit)
	if collector == nil || level < logger.Debug {
		return nil
	}
	if level >= logger.Trace {
		return collector.Middleware()
	}
	return collector.MetadataMiddleware()
}

func httpLoggerWithContent(rt netHTTP.RoundTripper, headers, bodies bool) netHTTP.RoundTripper {
	if !headers {
		return rt
	}

	l := &httpretty.Logger{
		Time:            true,
		TLS:             true,
		Auth:            true,
		RequestHeader:   true,
		RequestBody:     bodies,
		ResponseHeader:  true,
		ResponseBody:    bodies,
		Colors:          true,
		Formatters:      []httpretty.Formatter{&httpretty.JSONFormatter{}},
		MaxResponseBody: int64(properties.Int(4*1024, "http.log.response.body.length")),
	}
	l.SkipHeader(logger.SensitiveHeaders)
	return l.RoundTripper(rt)
}
