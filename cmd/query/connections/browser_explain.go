package connections

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/tracing/sqlserver/showplan"
)

type explainRequest struct {
	SQL      string `json:"sql"`
	Database string `json:"database,omitempty"`
}

type estimatedPlan struct {
	Plan   string              `json:"plan"`
	Parsed *showplan.QueryPlan `json:"parsed"`
	Format string              `json:"format"`
}

func (h *connectionBrowserHandler) serveExplain(w http.ResponseWriter, r *http.Request, conn *models.Connection) {
	if conn.Type != models.ConnectionTypeSQLServer {
		http.Error(w, "estimated plans require SQL Server", http.StatusBadRequest)
		return
	}
	var request explainRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if decoder.Decode(new(any)) != io.EOF {
		http.Error(w, "expected one statement request", http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(request.SQL) == "" {
		http.Error(w, "sql is required", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	client, err := h.sqlClient(ctx, conn, sqlClientOptions{Database: request.Database})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	defer client.Close()
	xml, err := showplan.ExplainPlan(ctx, client, showplan.ExplainRequest{SQL: request.SQL})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	parsed, err := showplan.ParsePlan(xml)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	parsed.RawXML = ""
	writeJSON(w, estimatedPlan{Plan: xml, Parsed: parsed, Format: "xml"})
}
