// Package endpoint keeps credentials from going where they should not.
package endpoint

import (
	"net"
	"net/http"
	"net/url"
	"strings"
)

// Secure reports whether an address can be sent a credential: it is https, or on
// this machine.
func Secure(address string) bool {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" || u.User != nil {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return u.Scheme == "https" || u.Scheme == "http" && (u.Hostname() == "localhost" || ip != nil && ip.IsLoopback())
}

// Redact is an address for an error, without what can be a password: its userinfo,
// query and fragment.
func Redact(address string) string {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" && strings.ContainsAny(address, "@?#") {
		return "(hidden)"
	}
	if u.Host == "" {
		return address
	}
	out := u.Scheme + "://"
	if u.User != nil {
		out += "(hidden)@"
	}
	out += u.Host + u.EscapedPath()
	if u.RawQuery != "" || u.Fragment != "" {
		out += "?(hidden)"
	}
	return out
}

// NoRedirect is the CheckRedirect of a client whose requests have a credential in a
// header of their own or in the body, which net/http would send on to another host.
func NoRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
