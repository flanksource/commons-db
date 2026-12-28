package connection

import (
	"errors"
	"fmt"
	netHTTP "net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/flanksource/commons-db/internal/secretheaders"
	"github.com/flanksource/commons-db/k8s/light"
)

// transportHeaders are decided by the HTTP client, which ignores them or breaks
// when a connection sets them.
var transportHeaders = []string{"Host", "Content-Length", "Transfer-Encoding", "Trailer", "Te", "Connection", "Keep-Alive", "Proxy-Connection", "Upgrade"}

// HeaderValues are the headers of a hydrated connection, for a client that is no
// http.RoundTripper. They are for the connection's own address: Transport and
// CreateHTTPClient send them to no other.
func (h HTTPConnection) HeaderValues() (netHTTP.Header, error) {
	values := netHTTP.Header{}
	for i, header := range h.Headers {
		if !isHeaderName(header.Name) {
			return nil, fmt.Errorf("header %d of the connection has no name, or one that is not valid", i+1)
		}
		name := netHTTP.CanonicalHeaderKey(header.Name)
		if slices.Contains(transportHeaders, name) {
			return nil, fmt.Errorf("a connection cannot set the header %s", name)
		}
		value := strings.TrimSpace(header.ValueStatic)
		if value == "" {
			return nil, fmt.Errorf("the header %s of the connection has no value", name)
		}
		if strings.ContainsFunc(value, func(r rune) bool { return r < ' ' && r != '\t' || r == 0x7f }) {
			return nil, fmt.Errorf("the value of the header %s of the connection has a line break or another control character", name)
		}
		values.Add(name, value)
	}
	if other := h.authorization(); other != "" && values.Get("Authorization") != "" {
		return nil, fmt.Errorf("the connection sets Authorization both in its headers and with %s: keep one of them", other)
	}
	return values, nil
}

// authorization is what else sets the Authorization header.
func (h HTTPConnection) authorization() string {
	switch {
	case !h.HTTPBasicAuth.IsEmpty():
		return "a username or password"
	case !h.Bearer.IsEmpty():
		return "a bearer token"
	case !h.OAuth.IsEmpty():
		return "oauth"
	}
	return ""
}

func isHeaderName(name string) bool {
	const allowed = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789!#$%&'*+-.^_`|~"
	return name != "" && strings.Trim(name, allowed) == ""
}

// sendHeaders is a middleware with the connection's headers, or nil when it has
// none.
func (h HTTPConnection) sendHeaders() (func(netHTTP.RoundTripper) netHTTP.RoundTripper, error) {
	if len(h.Headers) == 0 {
		return nil, nil
	}
	values, err := h.HeaderValues()
	if err != nil {
		return nil, err
	}
	address, err := url.Parse(strings.TrimSpace(h.URL))
	if err != nil || address.Host == "" {
		return nil, errors.New("a connection with headers needs a url, which is the only place that they are sent to")
	}
	return func(next netHTTP.RoundTripper) netHTTP.RoundTripper {
		return secretheaders.Send(address, values, light.WithoutFetchRedirects(next))
	}, nil
}
