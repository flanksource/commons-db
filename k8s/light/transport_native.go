//go:build !js

package light

import netHTTP "net/http"

// withoutFetchRedirects is base: only net/http in a js build sends requests
// through something that follows redirects by itself.
func withoutFetchRedirects(base netHTTP.RoundTripper) netHTTP.RoundTripper { return base }
