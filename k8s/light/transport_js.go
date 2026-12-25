package light

import (
	netHTTP "net/http"
	"strings"
	"syscall/js"
)

// fetchUnused is when net/http dials instead of using the runtime's fetch, by
// the test that it makes itself: it keeps to a network of its own under Node.
var fetchUnused = js.Global().Get("fetch").IsUndefined() ||
	js.Global().Get("process").Type() == js.TypeObject && strings.HasPrefix(js.Global().Get("process").Get("argv0").String(), "node")

// withoutFetchRedirects makes fetch hand a redirect back, which it otherwise
// follows with the request's body and credentials before Go sees it.
func withoutFetchRedirects(base netHTTP.RoundTripper) netHTTP.RoundTripper {
	if fetchUnused {
		return base
	}
	inner := base
	for {
		wrapper, ok := inner.(interface{ WrappedRoundTripper() netHTTP.RoundTripper })
		if !ok {
			break
		}
		inner = wrapper.WrappedRoundTripper()
	}
	if t, ok := inner.(*netHTTP.Transport); ok && (t.Dial != nil || t.DialContext != nil || t.DialTLS != nil || t.DialTLSContext != nil) { //nolint:staticcheck // net/http checks all dialers
		return base
	}
	return manualRedirects{base}
}

type manualRedirects struct{ base netHTTP.RoundTripper }

func (r manualRedirects) RoundTrip(request *netHTTP.Request) (*netHTTP.Response, error) {
	request = request.Clone(request.Context())
	// net/http takes this as an option of fetch, and does not send it.
	request.Header.Set("js.fetch:redirect", "manual")
	return r.base.RoundTrip(request)
}
