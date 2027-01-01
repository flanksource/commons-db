package app

import (
	"net/http"
	"strings"

	"github.com/flanksource/commons-db/cmd/query/profiles"
)

// refuseCrossOriginWrites rejects a request that changes something when a page of another
// origin made the browser send it. A JSON body sent as text/plain needs no preflight, so
// without this any page the user visits could save a profile here and run it, and with the
// exec provider enabled that profile runs a command of the page's choosing. A caller that is
// not a browser sends neither Sec-Fetch-Site nor Origin and is unaffected.
//
// Two writes answer other origins on purpose, and clear their own preflight: running a saved
// profile, and clearing the devtools records.
func refuseCrossOriginWrites(prefix string, next http.Handler) http.Handler {
	protection := http.NewCrossOriginProtection()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := protection.Check(r); err != nil && !answersOtherOrigins(prefix, r) {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func answersOtherOrigins(prefix string, r *http.Request) bool {
	path := strings.TrimSuffix(r.URL.Path, "/")
	if r.Method == http.MethodDelete {
		return path == prefix+"/devtools/records"
	}
	name, ok := strings.CutPrefix(path, prefix+"/profile/")
	return ok && r.Method == http.MethodPost && name != "" && name != profiles.SampleProfileName && !strings.Contains(name, "/")
}
