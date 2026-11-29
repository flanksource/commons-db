package sessions

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/flanksource/commons-db/query"
	"github.com/stretchr/testify/require"
)

// A follow session is a run too: a chosen `__connection` has to reach it, or the
// table would show one connection's rows while the tail streams another's. A
// connection that cannot serve the profile is refused, not silently ignored.
func TestSessionAPIStartRefusesAConnectionOverrideTheProfileCannotTake(t *testing.T) {
	query.RegisterProvider(&sessionStreamMock{typ: "sess-override-trace", rows: []query.Row{{"n": 1.0}}})
	h, _ := newSessionAPITest(t, query.RegistryOptions{MaxSessions: 5}, traceTestProfile("override trace", "sess-override-trace"))

	rec := doReq(h, http.MethodPost, "/api/v1/profile/override-trace/sessions?__connection="+url.QueryEscape("connection://es"))

	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), `provider "sess-override-trace" does not take a connection override`)
}

func TestSessionAPIStartRefusesAnInlineConnectionOverride(t *testing.T) {
	query.RegisterProvider(&sessionStreamMock{typ: "sess-override-inline", rows: []query.Row{{"n": 1.0}}})
	h, _ := newSessionAPITest(t, query.RegistryOptions{MaxSessions: 5}, traceTestProfile("override inline", "sess-override-inline"))

	rec := doReq(h, http.MethodPost, "/api/v1/profile/override-inline/sessions?__connection="+url.QueryEscape("postgres://u:p@db/app"))

	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "must be a connection://<namespace>/<name> reference or a connection id")
}
