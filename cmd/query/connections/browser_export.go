package connections

import (
	"encoding/json"
	"fmt"
	"iter"
	"net/http"
	"strconv"
	"strings"

	"github.com/flanksource/commons-db/cmd/query/devtools"
	"github.com/flanksource/commons-db/cmd/query/profiles"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/query"
	"github.com/google/uuid"
)

const (
	// exportPage is the page the console shows, exportAll every row the file has
	// room for. Only a SQL result has pages.
	exportPage = "page"
	exportAll  = "all"
)

// browserExportRequest is a query the console ran, with the file to write its
// rows as.
type browserExportRequest struct {
	browserQueryRequest
	Format string `json:"format"`
	Scope  string `json:"scope,omitempty"`
}

// serveExport prepares an export: it answers with the id of the file to
// download from /export/{id}, once, whose progress is at /export/{id}/status.
func (h *connectionBrowserHandler) serveExport(w http.ResponseWriter, r *http.Request, conn *models.Connection) {
	descriptor, ok := descriptorForConnection(conn.Type)
	if !ok || descriptor.Kind != "query" {
		http.Error(w, "connection does not support queries", http.StatusBadRequest)
		return
	}
	var request browserExportRequest
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		http.Error(w, "decode browser export: "+err.Error(), http.StatusBadRequest)
		return
	}
	if err := request.validateExport(descriptor, profiles.RowsExport{Format: request.Format}); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	id := uuid.NewString()
	if err := h.exports.Add(id, conn.ID.String(), request); err != nil {
		http.Error(w, err.Error(), http.StatusTooManyRequests)
		return
	}
	writeJSON(w, map[string]string{"id": id})
}

func (h *connectionBrowserHandler) serveExportFile(w http.ResponseWriter, r *http.Request, conn *models.Connection, resource string) {
	if id, asked := strings.CutSuffix(resource, "/status"); asked {
		status, ok := h.exports.Status(id, conn.ID.String())
		if !ok {
			http.Error(w, "no such export", http.StatusNotFound)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, status)
		return
	}
	request, track, ok := h.exports.Claim(resource, conn.ID.String())
	if !ok {
		http.Error(w, "this download was already started or has expired; export again", http.StatusGone)
		return
	}
	defer track.Close()
	sent := &profiles.SentWriter{ResponseWriter: w}
	truncated, err := h.writeExport(sent, r, conn, request, track)
	if err == nil {
		track.Done(truncated)
		return
	}
	track.Fail(profiles.ExportFailure(r, err))
	if sent.Started {
		panic(http.ErrAbortHandler)
	}
	w.Header().Del("Content-Disposition")
	writeBrowserQueryError(w, err, nil, http.StatusUnprocessableEntity)
}

// writeExport runs the query again and writes its rows as they are read.
// Running it again is why a statement that writes is refused.
func (h *connectionBrowserHandler) writeExport(
	w http.ResponseWriter, r *http.Request, conn *models.Connection, request browserExportRequest, track *profiles.ExportTrack,
) (truncated bool, err error) {
	descriptor, _ := descriptorForConnection(conn.Type)
	export := profiles.RowsExport{Format: request.Format, Track: track}
	if request.Scope == exportAll {
		export.Meter = profiles.NewExportMeter(request.Format)
		request.page = &query.PageRequest{Limit: export.Meter.MaxRows(), Strategy: query.PagingOffset, SkipTotal: true}
	}

	read := &exportRead{run: func(each func([]string, query.Row) bool) (browserQueryResult, error) {
		request.each = each
		return h.runQuery(r, conn, descriptor, request.browserQueryRequest, devtools.RecorderFromRequest(r))
	}}
	next, stop := iter.Pull2(read.rows)
	defer stop()
	// The first row brings the columns, and a query that fails does so before
	// any of the file is sent.
	first, err, ok := next()
	if err != nil {
		return false, err
	}
	export.Columns = read.columns
	export.Rows = func(yield func(query.Row, error) bool) {
		for row, err := first, error(nil); ok; row, err, ok = next() {
			if !yield(row, err) || err != nil {
				return
			}
		}
	}
	header := w.Header()
	header.Set("Content-Type", export.ContentType())
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Content-Disposition", "attachment; filename="+strconv.Quote(export.Filename("query-results")))
	truncated, err = profiles.WriteRows(r.Context(), w, export)
	return truncated || (request.Scope == exportAll && read.more), err
}

// exportRead is a query's rows as they are read, and what is known of them once
// the first has arrived.
type exportRead struct {
	run     func(each func([]string, query.Row) bool) (browserQueryResult, error)
	columns []query.ColumnDef
	// more reports rows past the last the read was allowed.
	more bool
}

func (e *exportRead) rows(yield func(query.Row, error) bool) {
	stopped := false
	result, err := e.run(func(columns []string, row query.Row) bool {
		if e.columns == nil {
			e.columns = exportColumns(columns)
		}
		stopped = !yield(row, nil)
		return !stopped
	})
	if stopped {
		return
	}
	if err != nil {
		yield(nil, err)
		return
	}
	e.more = result.Pagination != nil && result.Pagination.HasMore
	if e.columns == nil {
		names := make([]string, len(result.Columns))
		for index, column := range result.Columns {
			names[index] = column.Name
		}
		e.columns = exportColumns(names)
	}
	if len(e.columns) == 0 {
		e.columns = profiles.ColumnsOf(result.Rows)
	}
	// Only a SQL read hands its rows over one at a time.
	for _, row := range result.Rows {
		if !yield(row, nil) {
			return
		}
	}
}

// exportColumns are the file's columns, spelled as the query named them.
func exportColumns(names []string) []query.ColumnDef {
	columns := make([]query.ColumnDef, len(names))
	for index, name := range names {
		columns[index] = query.ColumnDef{Name: name, Label: name}
	}
	return columns
}

func (r *browserExportRequest) validateExport(descriptor browserDescriptor, export profiles.RowsExport) error {
	if err := r.prepare(descriptor); err != nil {
		return err
	}
	if err := export.Validate(); err != nil {
		return err
	}
	switch r.Scope {
	case "", exportPage, exportAll:
	default:
		return fmt.Errorf("export scope %q is neither %s nor %s", r.Scope, exportPage, exportAll)
	}
	if descriptor.Language != "sql" {
		return nil
	}
	if err := query.ValidateReadOnlySQL(r.Query); err != nil {
		return fmt.Errorf("an export runs the query again, so it must only read: %w", err)
	}
	return nil
}
