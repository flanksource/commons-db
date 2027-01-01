package profiles

import (
	"bytes"
	stdcontext "context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/flanksource/clicky/formatters"
	"github.com/flanksource/clicky/formatters/excel"
	"github.com/flanksource/clicky/formatters/pdf"
	rpchttp "github.com/flanksource/clicky/rpc/http"
	"github.com/flanksource/commons-db/cmd/query/devtools"
	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/profilestore"
	"github.com/google/uuid"
)

// maxPDFRows is a format ceiling, not a paging one: a PDF stops being readable
// long before the export ceiling. The page and export ceilings belong to the
// profile — query.RowLimits, resolved per request — which documents how the
// three differ.
const maxPDFRows = 1000

// execHandler serves profile execution and negotiated page/all-row exports at
// {prefix}/profile/{name}. Schema requests and every other path fall through to
// next.
type execHandler struct {
	prefix string
	ctx    dbcontext.Context
	store  profilestore.Store
	next   http.Handler
	// prepare runs before the rows are read; nil when the service has no
	// BeforeExecute hook.
	prepare profilestore.BeforeExecuteFunc
	exports ExportDownloads[struct{}]
}

// ExportIDParam names a download by an id of the page's choosing, whose
// progress is then at {prefix}/profile-export/{id}.
const ExportIDParam = "__export"

var registerExportFormats = sync.OnceFunc(func() {
	excel.Use()
	pdf.Use()
})

func newExecHandler(prefix string, ctx dbcontext.Context, store profilestore.Store, next http.Handler) *execHandler {
	registerExportFormats()
	return &execHandler{prefix: strings.TrimRight(prefix, "/"), ctx: ctx, store: store, next: next}
}

func (h *execHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPut {
		if name, ok := h.connectionProfileName(r.URL.EscapedPath()); ok {
			h.mapConnection(w, r, name)
			return
		}
	}
	if r.Method == http.MethodGet || r.Method == http.MethodPost {
		if name, tail, ok := h.tracesPath(r.URL.EscapedPath()); ok {
			h.serveTraces(w, r, name, tail)
			return
		}
	}
	if id, ok := strings.CutPrefix(r.URL.Path, h.prefix+"/profile-export/"); ok && r.Method == http.MethodGet {
		// The page may ask before its download arrives, or has got this far.
		status, known := h.exports.Status(id, "")
		if !known {
			status.State = ExportWaiting
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(status)
		return
	}
	// HEAD answers the same question as GET and is how a caller reads the paging
	// headers — the total above all — without paying for the rows. The body is
	// discarded rather than never produced: the totals it reports are only known
	// by running the page.
	if (r.Method == http.MethodGet || r.Method == http.MethodHead) && !wantsSchema(r) && !wantsLookup(r) {
		if name, ok := h.profileName(r.URL.EscapedPath()); ok {
			if r.Method == http.MethodHead {
				w = headResponseWriter{w}
			}
			if id := r.URL.Query().Get(ExportIDParam); id != "" && r.Method == http.MethodGet {
				h.executeTracked(w, r, name, id)
				return
			}
			h.execute(w, r, name, nil)
			return
		}
	}
	// A selection too large for a query string is POSTed as a body. Ad-hoc
	// sampling is a different POST on a sibling path, so it is excluded by name
	// rather than swallowed here.
	if r.Method == http.MethodPost {
		if name, ok := h.profileName(r.URL.EscapedPath()); ok && name != SampleProfileName {
			h.execute(w, r, name, nil)
			return
		}
	}
	if r.Method == http.MethodOptions {
		if name, ok := h.profileName(r.URL.EscapedPath()); ok && name != SampleProfileName {
			// Without the origin, the preflight fails and the request it was
			// clearing is never sent — so the methods allowed here would never
			// be reached.
			setCORSHeaders(w)
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			// The arming headers have to clear preflight too, or a cross-origin
			// console silently gets an unarmed run and no record — the failure
			// looks like the server ignoring it rather than the browser dropping
			// the header before it left.
			w.Header().Set("Access-Control-Allow-Headers",
				"Content-Type, "+devtools.LevelHeader+", "+devtools.RefreshHeader)
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	if wantsLookup(r) {
		r = withLookupConnection(r)
	}
	h.next.ServeHTTP(w, r)
}

// headResponseWriter keeps the headers and drops the body, so a HEAD answers
// with exactly the metadata its GET would carry.
type headResponseWriter struct{ http.ResponseWriter }

func (headResponseWriter) Write(body []byte) (int, error) { return len(body), nil }

// Flush is preserved so a streaming export still runs to completion — its
// trailer and its ceiling are only resolved by reading to the end.
func (h headResponseWriter) Flush() {
	if flusher, ok := h.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (h headResponseWriter) Unwrap() http.ResponseWriter { return h.ResponseWriter }

func (h *execHandler) connectionProfileName(path string) (string, bool) {
	rel := strings.Trim(strings.TrimPrefix(strings.TrimSuffix(path, "/"), h.prefix), "/")
	parts := strings.Split(rel, "/")
	if len(parts) != 3 || parts[0] != "profile" || parts[1] == "" || parts[2] != "connection" {
		return "", false
	}
	name, err := url.PathUnescape(parts[1])
	return name, err == nil
}

// profileName returns the {name} segment of {prefix}/profile/{name}, or false.
func (h *execHandler) profileName(path string) (string, bool) {
	rel := strings.Trim(strings.TrimPrefix(strings.TrimSuffix(path, "/"), h.prefix), "/")
	if !strings.HasPrefix(rel, "profile/") {
		return "", false
	}
	name := strings.TrimPrefix(rel, "profile/")
	if name == "" || strings.Contains(name, "/") {
		return "", false
	}
	name, err := url.PathUnescape(name)
	return name, err == nil
}

// executionRequest is one profile execution as the transport resolved it: the
// stored profile, the parameters the caller supplied, and the export asked for.
// Shared by the execution itself and by the info request that reports on it, so
// the two can never disagree about which query a URL names.
type executionRequest struct {
	profile query.Profile
	params  map[string]any
	export  exportRequest
}

// resolveProfile is the stored profile a URL names, over the connection the
// request picked for it. It writes its own failure response and reports false
// when it did.
func (h *execHandler) resolveProfile(w http.ResponseWriter, r *http.Request, name string) (query.Profile, bool) {
	name, err := h.storedProfileName(r.Context(), name)
	switch {
	case errors.Is(err, ErrProfileSurfaceNotFound):
		writeExecError(w, http.StatusNotFound, "profile_not_found", err)
		return query.Profile{}, false
	case errors.Is(err, ErrProfileSurfaceConflict):
		writeExecError(w, http.StatusInternalServerError, "profile_surface_conflict", err)
		return query.Profile{}, false
	case err != nil:
		writeExecError(w, http.StatusInternalServerError, "profile_store_failed", err)
		return query.Profile{}, false
	}
	resolved, err := Resolve(r.Context(), h.store, name)
	if err != nil {
		if errors.Is(err, dbcontext.ErrConnectionExpired) {
			writeExecError(w, http.StatusGone, "snapshot_expired", err)
			return query.Profile{}, false
		}
		writeExecError(w, http.StatusNotFound, "profile_not_found", err)
		return query.Profile{}, false
	}
	p := resolved.Profile
	// Before the opentelemetry check below: a run that names its own connection
	// has no need of the stored mapping that check asks for.
	if r.URL.Query().Has(ConnectionParam) {
		overridden, err := OverrideConnection(h.ctx, p, r.URL.Query().Get(ConnectionParam))
		if err != nil {
			rejected := err.(*ConnectionOverrideError)
			writeExecError(w, rejected.Status, rejected.Code, rejected)
			return query.Profile{}, false
		}
		p = overridden
	}
	p, err = resolveRequiredConnection(h.ctx.Wrap(r.Context()), p)
	if err != nil {
		writeExecError(w, http.StatusInternalServerError, "default_connection_failed", err)
		return query.Profile{}, false
	}
	if requiresCallerConnection(p) {
		h.writeConnectionRequired(w, name, resolved.ConnectionProfile)
		return query.Profile{}, false
	}
	return p, true
}

// resolveExecution answers every question a profile URL raises before its rows
// are read. It writes its own failure response and reports false when it did.
func (h *execHandler) resolveExecution(w http.ResponseWriter, r *http.Request, name string) (executionRequest, bool) {
	p, ok := h.resolveProfile(w, r, name)
	if !ok {
		return executionRequest{}, false
	}
	params, err := executeParams(r, p)
	if err != nil {
		writeExecError(w, http.StatusBadRequest, "invalid_params", err)
		return executionRequest{}, false
	}

	export, err := parseExportRequest(r, p)
	if err != nil {
		writeExecError(w, http.StatusBadRequest, "invalid_export_request", err)
		return executionRequest{}, false
	}
	export.maxRows = p.RowLimits().MaxExportRows
	// A ceiling the profile sets is its author's to answer for. A PDF is metered
	// where it is rendered, since it is refused rather than cut.
	if export.scope == "all" && export.format != "pdf" && !p.SetsExportRows() {
		export.meter = newExportMeter(export.format, currentExportBudget())
		export.maxRows = export.meter.MaxRows()
	}
	return executionRequest{profile: p, params: params, export: export}, true
}

// executionContext is the cancellable context an execution runs under: the
// server's, cancelled when the caller hangs up.
func (h *execHandler) executionContext(r *http.Request) (dbcontext.Context, stdcontext.CancelFunc) {
	base, cancel := stdcontext.WithCancel(h.ctx.Context)
	// The engine's Server-Timing phases land in an accumulator of the execution's
	// own; liftTimings moves them onto the request's before its headers go out.
	if _, timed := rpchttp.TimingsFromContext(r.Context()); timed {
		base, _ = rpchttp.WithTimings(base)
	}
	go func() {
		select {
		case <-r.Context().Done():
			cancel()
		case <-base.Done():
		}
	}()
	// The execution context is derived from the server's context, not the
	// request's — only cancellation is bridged above — so an armed request's
	// recorder has to be lifted across explicitly. Nil for every ordinary
	// request, which query.WithRecorder and every recorder method tolerate.
	ctx := WithProfiles(h.ctx.Wrap(base), h.store, h.prepare, r.Context())
	return devtools.WithRequestRecorder(ctx, r), cancel
}

// liftTimings adds the execution's Server-Timing phases to the request's
// accumulator, which TimingMiddleware stamps on the first write. It runs once,
// after the rows a header can describe are resolved: phases a streaming export
// spends after the headers are written could not be reported anyway.
func liftTimings(execCtx stdcontext.Context, r *http.Request) {
	timings, ok := rpchttp.TimingsFromContext(execCtx)
	if !ok {
		return
	}
	for _, metric := range timings.Metrics() {
		rpchttp.AddTiming(r.Context(), metric)
	}
}

// executeTracked is execute for a download whose page follows its progress.
func (h *execHandler) executeTracked(w http.ResponseWriter, r *http.Request, name, id string) {
	if _, err := uuid.Parse(id); err != nil {
		writeExecError(w, http.StatusBadRequest, "invalid_export_id", err)
		return
	}
	if err := h.exports.Add(id, "", struct{}{}); err != nil {
		writeExecError(w, http.StatusConflict, "export_not_started", err)
		return
	}
	_, track, ok := h.exports.Claim(id, "")
	if !ok {
		writeExecError(w, http.StatusConflict, "export_not_started", errors.New("this export was already started"))
		return
	}
	defer track.Close()
	sent := &SentWriter{ResponseWriter: w}
	h.execute(sent, r, name, track)
	if reason, refused := sent.refusal(); refused {
		track.Fail(reason)
	}
}

func (h *execHandler) execute(w http.ResponseWriter, r *http.Request, name string, track *ExportTrack) {
	// Before anything that can fail: every error below is one a browser has to
	// be able to read to act on.
	setCORSHeaders(w)

	execCtx, cancel := h.executionContext(r)
	defer cancel()

	request, ok := h.resolveExecution(w, r, name)
	if !ok {
		return
	}
	p, params, export := request.profile, request.params, request.export

	if export.scope == "all" && export.format == "clicky-json" {
		writeExecError(w, http.StatusUnprocessableEntity, "format_not_exportable",
			errors.New("clicky-json is an interactive page format; choose an export format"))
		return
	}
	// A tabular format flattens rows onto one column set, and a profile that
	// declares none has that set derived from the first row alone — so a key that
	// only appears later is dropped silently. The scope does not change that: a
	// page of a document-shaped backend is as heterogeneous as all of it. Refusing
	// is the only answer that does not hand back a file which looks complete.
	if len(p.Columns) == 0 && isTabularExport(export.format) {
		writeExecError(w, http.StatusUnprocessableEntity, "columns_required",
			errors.New("tabular exports require declared profile columns"))
		return
	}
	// The hook prepares data for this request, so it runs under the request's
	// own context, as it does on every other read path: what a middleware bound
	// to the request — whose tenant, whose store — is what it prepares for, and
	// the execution context carries only the server's values.
	if h.prepare != nil {
		release, err := profilestore.PrepareReads(r.Context(), h.prepare, []profilestore.ReadRequest{{Profile: p, Params: params}})
		if err != nil {
			writePrepareError(w, err)
			return
		}
		defer release()
	}

	response, err := exportRows(execCtx, p, params, export)
	liftTimings(execCtx, r)
	if response.maxRows > 0 {
		export.maxRows = response.maxRows
	}
	if err != nil {
		// A stale cursor is the caller's to fix by starting the walk again, so
		// it is a 400 rather than a 500 — and it says which input moved.
		if errors.Is(err, query.ErrCursorStale) {
			writeExecError(w, http.StatusBadRequest, "cursor_stale", err)
			return
		}
		writeExecError(w, http.StatusBadRequest, "query_failed", err)
		return
	}

	if export.format == query.ClickyPageFormat {
		page, err := query.CollectRows(response.rows)
		if err != nil {
			writeExecError(w, http.StatusInternalServerError, "query_failed", err)
			return
		}
		// A request scoped to one trace is a trace view's, which reads each
		// row's span document rather than the table's cells.
		if _, scoped := params[query.TraceScopeKey]; scoped {
			p = p.WithTraceDocument()
		}
		// The rendering a session presents its streamed rows through too.
		output, err := query.RenderClickyPage(p, page)
		if err != nil {
			writeExecError(w, http.StatusInternalServerError, "render_failed", err)
			return
		}
		setExportHeaders(w, r, p.Name, export, response)
		_, _ = w.Write([]byte(output))
		return
	}

	columns, err := query.ClickyColumns(p)
	if err != nil {
		writeExecError(w, http.StatusInternalServerError, "render_failed", err)
		return
	}
	rows := response.rows
	switch export.format {
	case "csv":
		rows = convertRows(columns, rows, query.CSVRow)
		columns = query.CSVColumns(columns)
	case "excel":
		rows = convertRows(columns, rows, query.ExcelRow)
		columns = query.ExcelColumns(columns)
	}
	clickyRows := newProfileClickyRows(rows, columns, response.ceiling)
	clickyRows.track = track
	opts := formatters.StreamOptions{Format: export.format, FlushEvery: flushRows}
	if response.mode == "streaming" {
		clickyRows.meter = export.meter
	}
	if export.format == "pdf" {
		clickyRows.meter, clickyRows.refusing = newExportMeter("pdf", currentExportBudget()), true
		opts.MaxRows = maxPDFRows
		// A PDF's ceiling is its own and lower than the profile's, so the profile's
		// is not the number to report. Overshooting it is refused rather than
		// truncated: a PDF that silently drops four fifths of its rows looks
		// exactly like a complete one.
		var output bytes.Buffer
		if _, err := formatters.WriteTableStream(r.Context(), &output, clickyRows, opts); err != nil {
			writeExecError(w, http.StatusUnprocessableEntity, "render_failed", err)
			return
		}
		// A PDF is buffered, so whether a ceiling bit is known before a byte is
		// written and belongs in the headers rather than a trailer.
		response.truncated = response.truncated || clickyRows.overflowed
		response.ceiling = 0
		export.maxRows = clickyRows.meter.Estimate()
		setExportHeaders(w, r, p.Name, export, response)
		_, _ = w.Write(output.Bytes())
		track.Done(export.scope == "all" && response.truncated)
		return
	}

	setExportHeaders(w, r, p.Name, export, response)
	sent := &SentWriter{ResponseWriter: w}
	if _, err := formatters.WriteTableStream(r.Context(), sent, clickyRows, opts); err != nil {
		if !sent.Started {
			w.Header().Del("Content-Disposition")
			w.Header().Del("Trailer")
			writeExecError(w, http.StatusUnprocessableEntity, "query_failed", err)
			return
		}
		execCtx.Warnf("profile %q export failed after streaming began: %v", p.Name, err)
		track.Fail(ExportFailure(r, err))
		panic(http.ErrAbortHandler)
	}
	track.Done(export.scope == "all" && (response.truncated || clickyRows.overflowed))
	// Whether the ceiling bit is only knowable now, which is why it was
	// declared as a trailer: an export that stopped short and said nothing is
	// indistinguishable from one that finished.
	if clickyRows.overflowed {
		execCtx.Warnf("profile %q: export reached its %d row ceiling with more rows to come", p.Name, export.maxRows)
		w.Header().Set("X-Truncated", "true")
	}
}

func (h *execHandler) storedProfileName(ctx stdcontext.Context, name string) (string, error) {
	return StoredProfileName(ctx, h.store, name)
}

var (
	// ErrProfileSurfaceNotFound reports a surface key no profile claims.
	ErrProfileSurfaceNotFound = errors.New("profile surface not found")

	// ErrProfileSurfaceConflict reports two profiles whose names slug to one
	// surface key. Serving either would be a choice made by listing order, so
	// the key serves neither until one is renamed.
	ErrProfileSurfaceConflict = errors.New("profile surface claimed by more than one profile")
)

// StoredProfileName maps a surface key (profile-<slug>) to the name the store
// holds the profile under, and passes any other name through. It lists the
// store rather than asking it, because only the whole list — virtual profiles
// included — knows every name a slug can belong to, and whether it belongs to
// more than one. Every transport addressing a profile by URL maps through it.
func StoredProfileName(ctx stdcontext.Context, store profilestore.Store, name string) (string, error) {
	if !strings.HasPrefix(name, "profile-") {
		return name, nil
	}
	stored, err := store.List(ctx)
	if err != nil {
		return "", fmt.Errorf("list profiles for surface %q: %w", name, err)
	}
	var claimed []string
	for _, profile := range stored {
		if SurfaceKey(profile.Name) == name {
			claimed = append(claimed, profile.Name)
		}
	}
	switch len(claimed) {
	case 0:
		return "", fmt.Errorf("%w: %q", ErrProfileSurfaceNotFound, name)
	case 1:
		return claimed[0], nil
	default:
		return "", surfaceConflict(name, claimed)
	}
}

func surfaceConflict(key string, names []string) error {
	quoted := make([]string, len(names))
	for index, name := range names {
		quoted[index] = strconv.Quote(name)
	}
	return fmt.Errorf("%w: surface %q is claimed by profiles %s; rename one", ErrProfileSurfaceConflict, key, strings.Join(quoted, " and "))
}

// execError is the body every failed execution returns.
//
// The 409 that asks for a connection has always been structured, and a client
// that can branch on one code but has to string-match the rest is a client that
// breaks when a message is reworded. Code is the stable part; Message is for a
// person to read.
// Diagnostics is present when the failure carried the provider request that
// produced it — the statement, its bound arguments, the provider's own
// details. A message alone says a query failed; this says which one.
type execError struct {
	Code        string                     `json:"code"`
	Message     string                     `json:"message"`
	Diagnostics *query.ProviderDiagnostics `json:"diagnostics,omitempty"`
}

func writeExecError(w http.ResponseWriter, status int, code string, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(execError{
		Code:        code,
		Message:     err.Error(),
		Diagnostics: query.DiagnosticsFromError(err),
	})
}

type connectionMappingRequest struct {
	Connection string `json:"connection"`
}

func (h *execHandler) mapConnection(w http.ResponseWriter, r *http.Request, name string) {
	resolved, err := Resolve(r.Context(), h.store, name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	if resolved.Profile.Provider.Type != models.ConnectionTypeOpenTelemetry {
		http.Error(w, fmt.Sprintf("profile %q has provider type %q, expected %q", name, resolved.Profile.Provider.Type, models.ConnectionTypeOpenTelemetry), http.StatusBadRequest)
		return
	}
	var request connectionMappingRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, fmt.Sprintf("decode connection mapping: %v", err), http.StatusBadRequest)
		return
	}
	request.Connection = strings.TrimSpace(request.Connection)
	if request.Connection == "" {
		http.Error(w, "connection is required", http.StatusBadRequest)
		return
	}
	selected, err := dbcontext.FindConnectionByURL(h.ctx, request.Connection)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if selected == nil {
		http.Error(w, fmt.Sprintf("connection %q not found", request.Connection), http.StatusBadRequest)
		return
	}
	if selected.Type != models.ConnectionTypeOpenTelemetry {
		http.Error(w, fmt.Sprintf("connection %q has type %q, expected %q", selected.Name, selected.Type, models.ConnectionTypeOpenTelemetry), http.StatusBadRequest)
		return
	}
	owner, err := h.store.Get(r.Context(), resolved.ConnectionProfile)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	owner.Provider.Connection = request.Connection
	if err := h.store.Save(r.Context(), owner); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"profile": name, "mappingProfile": resolved.ConnectionProfile, "connection": request.Connection,
	})
}

func (h *execHandler) writeConnectionRequired(w http.ResponseWriter, profile, mappingProfile string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusConflict)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"code": "profile_connection_required", "profile": profile,
		"mappingProfile": mappingProfile, "connectionType": models.ConnectionTypeOpenTelemetry,
		"mappingUrl": h.prefix + "/profile/" + profile + "/connection",
	})
}

func parseExportRequest(r *http.Request, profile query.Profile) (exportRequest, error) {
	limits := profile.RowLimits()
	request := exportRequest{
		format:      RequestedFormat(r),
		scope:       r.URL.Query().Get("scope"),
		limit:       limits.PageSize,
		maxRows:     limits.MaxExportRows,
		maxPageSize: limits.MaxPageSize,
		pageable:    profile.Pageable() == nil,
		paging:      query.SupportsPaging(profile.Provider.Type),
	}
	if request.scope == "" {
		request.scope = "page"
	}
	if request.scope != "page" && request.scope != "all" {
		return request, fmt.Errorf("invalid export scope %q", request.scope)
	}
	if !supportedExportFormat(request.format) {
		return request, fmt.Errorf("unsupported export format %q", request.format)
	}
	limitParam := profile.ParamNameForRole(query.ParamRoleLimit, "limit")
	offsetParam := profile.ParamNameForRole(query.ParamRoleOffset, "offset")
	if value := r.URL.Query().Get(limitParam); value != "" {
		limit, err := strconv.Atoi(value)
		if err != nil || limit <= 0 || limit > limits.MaxPageSize {
			return request, fmt.Errorf("limit must be between 1 and %d; export more with scope=all", limits.MaxPageSize)
		}
		request.limit = limit
	}
	if value := r.URL.Query().Get(offsetParam); value != "" {
		offset, err := strconv.Atoi(value)
		if err != nil || offset < 0 {
			return request, fmt.Errorf("offset must be zero or greater")
		}
		request.offset = offset
	}
	sortParam := profile.ParamNameForRole(query.ParamRoleSort, "sort")
	orderParam := profile.ParamNameForRole(query.ParamRoleOrder, "order")
	if err := request.setSort(sortParam, r.URL.Query().Get(sortParam), r.URL.Query().Get(orderParam)); err != nil {
		return request, err
	}
	if value := r.URL.Query().Get("cursor"); value != "" {
		request.cursor = query.Cursor(value)
	}
	if request.scope == "all" {
		request.offset = 0
		request.cursor = ""
	}
	if !request.cursor.IsZero() && request.offset != 0 {
		return request, fmt.Errorf("a cursor already says where to resume, so it cannot be combined with an offset")
	}
	return request, nil
}

// reservedParam reports whether a query-string key is a transport concern (paging,
// format, content-negotiation) rather than a profile filter param.
func IsReservedParam(key string) bool {
	switch key {
	case "format", "scope", "page", "limit", "offset", "sort", "order", "filename", "_download", ExportIDParam, "args", "__schema", "__lookup", "__lookup_filter", "__lookup_q", ConnectionParam, devtools.LevelParam:
		return true
	default:
		return false
	}
}

func reservedParam(key string) bool { return IsReservedParam(key) }

func wantsLookup(r *http.Request) bool {
	return r.URL.Query().Get("__lookup") == "filters"
}
