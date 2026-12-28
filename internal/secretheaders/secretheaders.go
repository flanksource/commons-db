// Package secretheaders sends headers that nothing which watches a request may
// see. Their names are anything, so a log cannot tell that one is a secret.
package secretheaders

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/flanksource/commons/http/middlewares"
)

type headersKey struct{}

// Send adds headers to the requests for the scheme, host and port of address, and
// to no others, such as one that a redirect made.
func Send(address *url.URL, headers http.Header, next http.RoundTripper) http.RoundTripper {
	origin := originOf(address)
	return middlewares.RoundTripperFunc(func(request *http.Request) (*http.Response, error) {
		if originOf(request.URL) != origin {
			return next.RoundTrip(request)
		}
		response, err := next.RoundTrip(with(request.Clone(context.WithValue(request.Context(), headersKey{}, headers)), headers))
		if response != nil {
			response.Request = request
		}
		return response, err
	})
}

// Hide makes watch see the requests without the headers of Send, which are still
// sent.
func Hide(watch middlewares.Middleware) middlewares.Middleware {
	return func(next http.RoundTripper) http.RoundTripper {
		watched := watch(middlewares.RoundTripperFunc(func(request *http.Request) (*http.Response, error) {
			if headers := of(request); headers != nil {
				request = with(request.Clone(request.Context()), headers)
			}
			return next.RoundTrip(request)
		}))
		return middlewares.RoundTripperFunc(func(request *http.Request) (*http.Response, error) {
			if headers := of(request); headers != nil {
				request = request.Clone(request.Context())
				for name := range headers {
					request.Header.Del(name)
				}
			}
			return watched.RoundTrip(request)
		})
	}
}

func of(request *http.Request) http.Header {
	headers, _ := request.Context().Value(headersKey{}).(http.Header)
	return headers
}

func with(request *http.Request, headers http.Header) *http.Request {
	for name, values := range headers {
		request.Header[name] = values
	}
	return request
}

func originOf(address *url.URL) string {
	scheme, port := strings.ToLower(address.Scheme), address.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[scheme]
	}
	return scheme + "://" + strings.ToLower(address.Hostname()) + ":" + port
}
