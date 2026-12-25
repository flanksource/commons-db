package connection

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
	transport, ok := base.(*netHTTP.Transport)
	if !ok || fetchUnused || transport.Dial != nil || transport.DialContext != nil || transport.DialTLS != nil || transport.DialTLSContext != nil { //nolint:staticcheck // a caller may still set them
		return base
	}
	return manualRedirects{transport}
}

type manualRedirects struct{ base *netHTTP.Transport }

func (r manualRedirects) RoundTrip(request *netHTTP.Request) (*netHTTP.Response, error) {
	request = request.Clone(request.Context())
	// net/http takes this as an option of fetch, and does not send it.
	request.Header.Set("js.fetch:redirect", "manual")
	return r.base.RoundTrip(request)
}
