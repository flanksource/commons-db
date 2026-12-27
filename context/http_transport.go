package context

import (
	gocontext "context"
	"net/http"
	"strconv"
	"sync/atomic"
)

type httpTransportKey struct{}

type attachedHTTPTransport struct {
	http.RoundTripper
	// scope keeps what was read through one transport from answering for
	// another, which can reach a different server at the same address.
	scope string
}

var httpTransportScopes atomic.Uint64

// WithHTTPTransport sends the requests that connections make themselves through
// transport: those of an HTTP connection, and those of a Kubernetes connection
// to its cluster. A connection's own TLS settings are applied to a copy of it,
// which needs an *http.Transport; in a WebAssembly build also one that dials,
// since the runtime's fetch takes no TLS settings. Attached *http.Transport
// values supply routing. The connection or kubeconfig supplies the server name,
// roots, client certificate and InsecureSkipVerify. Custom TLS dialers are refused.
// Other RoundTrippers are trusted to verify peers and enforce single-hop requests.
//
// Each call makes a ConnectionCacheScope of its own, so attach a transport once
// and derive contexts from the result.
//
// A client-go client does not use it, nor does an HTTP connection whose URL is
// reached through a cluster's API server.
func (k Context) WithHTTPTransport(transport http.RoundTripper) Context {
	if typed, ok := transport.(*http.Transport); transport == nil || ok && typed == nil {
		panic("http transport is required")
	}
	return k.WithValue(httpTransportKey{}, attachedHTTPTransport{
		RoundTripper: transport, scope: strconv.FormatUint(httpTransportScopes.Add(1), 10),
	})
}

// HTTPTransport is the transport attached to ctx, nil when there is none.
func HTTPTransport(ctx gocontext.Context) http.RoundTripper {
	if ctx == nil {
		return nil
	}
	attached, _ := ctx.Value(httpTransportKey{}).(attachedHTTPTransport)
	return attached.RoundTripper
}
