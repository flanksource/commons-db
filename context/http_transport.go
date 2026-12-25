package context

import (
	gocontext "context"
	"net/http"
)

type httpTransportKey struct{}

// WithHTTPTransport sends the requests that connections make themselves through
// transport: those of an HTTP connection, and those of a Kubernetes connection
// to its cluster. A connection's own TLS settings are applied to a copy of it,
// which needs an *http.Transport; in a WebAssembly build also one that dials,
// since the runtime's fetch takes no TLS settings.
//
// A client-go client does not use it, nor does an HTTP connection whose URL is
// reached through a cluster's API server.
func (k Context) WithHTTPTransport(transport http.RoundTripper) Context {
	if transport == nil {
		panic("http transport is required")
	}
	return k.WithValue(httpTransportKey{}, transport)
}

// HTTPTransport is the transport attached to ctx, nil when there is none.
func HTTPTransport(ctx gocontext.Context) http.RoundTripper {
	if ctx == nil {
		return nil
	}
	transport, _ := ctx.Value(httpTransportKey{}).(http.RoundTripper)
	return transport
}
