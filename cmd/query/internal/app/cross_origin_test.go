package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRefuseCrossOriginWrites(t *testing.T) {
	crossSite := map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://example.com", "Content-Type": "text/plain"}
	for _, test := range []struct {
		name, method, path string
		headers            map[string]string
		reached            bool
	}{
		{"an inline profile sampled from another site", http.MethodPost, "/api/v1/profile/sample", crossSite, false},
		{"the same with the name escaped", http.MethodPost, "/api/v1/profile/s%61mple", crossSite, false},
		{"the same with a trailing slash", http.MethodPost, "/api/v1/profile/sample/", crossSite, false},
		{"a sample route from another site", http.MethodPost, "/api/v1/profile/sample/mapping", crossSite, false},
		{"another port of this machine", http.MethodPost, "/api/v1/profile/sample", map[string]string{"Sec-Fetch-Site": "same-site"}, false},
		{"an old browser that sends only Origin", http.MethodPost, "/api/v1/profile/sample", map[string]string{"Origin": "https://example.com"}, false},
		{"a profile created from another site", http.MethodPost, "/api/v1/profiles", crossSite, false},
		{"a profile saved from another site", http.MethodPut, "/api/v1/profile/sales", crossSite, false},
		{"a git cache action from another site", http.MethodPost, "/api/v1/git/cache-evict", crossSite, false},
		{"the page this server serves", http.MethodPost, "/api/v1/profile/sample", map[string]string{"Sec-Fetch-Site": "same-origin", "Origin": "http://example.test"}, true},
		{"a command-line client", http.MethodPost, "/api/v1/profile/sample", nil, true},
		{"a read from another site", http.MethodGet, "/api/v1/profile/sales", crossSite, true},
		{"a saved profile run from another site", http.MethodPost, "/api/v1/profile/sales", crossSite, true},
		{"devtools records cleared from another site", http.MethodDelete, "/api/v1/devtools/records", crossSite, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			next := &nextMarker{}
			request := httptest.NewRequest(test.method, "http://example.test"+test.path, strings.NewReader(`{}`))
			for key, value := range test.headers {
				request.Header.Set(key, value)
			}
			response := httptest.NewRecorder()
			refuseCrossOriginWrites("/api/v1", next).ServeHTTP(response, request)

			if next.hit != test.reached {
				t.Fatalf("reached the handler: %t, want %t (status %d)", next.hit, test.reached, response.Code)
			}
			if !test.reached && response.Code != http.StatusForbidden {
				t.Fatalf("status %d, want 403", response.Code)
			}
		})
	}
}
