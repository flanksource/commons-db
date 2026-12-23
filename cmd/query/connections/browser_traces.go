package connections

import (
	"context"
	"net/http"
	"strings"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/tracequery"
)

func (h *connectionBrowserHandler) serveTraces(w http.ResponseWriter, r *http.Request, conn *models.Connection, tail string) {
	if conn.Type != models.ConnectionTypeOpenSearch && conn.Type != models.ConnectionTypeOpenTelemetry {
		http.Error(w, "connection does not support OpenSearch traces", 400)
		return
	}
	service := tracequery.Service{Profile: func(ctx context.Context, r tracequery.Request) (dbcontext.Context, query.Profile, error) {
		profile, err := tracequery.ConnectionProfile(conn, r)
		return withBrowserConnection(h.ctx.Wrap(ctx), conn), profile, err
	}}
	traces := r.Clone(r.Context())
	traces.URL.Path, traces.URL.RawPath = strings.TrimPrefix(tail, "/traces"), ""
	tracequery.Handler(service, conn.ID.String()).ServeHTTP(w, traces)
}
