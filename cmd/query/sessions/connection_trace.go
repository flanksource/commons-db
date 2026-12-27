package sessions

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/flanksource/clicky/rpc"
	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/tracing"
	"github.com/flanksource/commons-db/tracing/sqlserver/xesession"
	"github.com/flanksource/commons-db/tracing/sqlserver/xetrace"
	"github.com/google/uuid"
)

// connectionTraceProfile is the virtual profile a connection's trace sessions
// are authorized and recorded under.
func connectionTraceProfile(id uuid.UUID) string {
	return "connection-" + id.String() + "-sql-xevent"
}

// connectionTraceInput is the body a connection trace is started with.
type connectionTraceInput struct {
	Database    string   `json:"database"`
	Users       []string `json:"users"`
	Apps        []string `json:"apps"`
	Hosts       []string `json:"hosts"`
	Events      []string `json:"events"`
	Types       []string `json:"types"`
	Tables      []string `json:"tables"`
	MinDuration string   `json:"minDuration"`
	Duration    string   `json:"duration"`
}

// providerOptions are the sqlserver-xevent options the input asks for. The
// form's database is one database pattern; left blank, the capture scopes to
// the connection's own database.
func (input connectionTraceInput) providerOptions(sessionName string) map[string]any {
	options := map[string]any{
		"sessionName": sessionName,
		"users":       input.Users, "apps": input.Apps, "hosts": input.Hosts,
		"events": input.Events, "types": input.Types, "tables": input.Tables, "minDuration": input.MinDuration,
	}
	if database := strings.TrimSpace(input.Database); database != "" {
		options["databases"] = []string{database}
	}
	return options
}

// startRequest is the recorded capture the input asks for, held to the
// connection: it is authorized and listed as the connection's virtual profile,
// and its rows outlive this process.
func (input connectionTraceInput) startRequest(id uuid.UUID, reference string, duration time.Duration) (tracing.StartRequest, error) {
	profile := connectionTraceProfile(id)
	// The server-side session carries the same name, so a DBA reading
	// sys.dm_xe_sessions can tell which connection asked for it.
	options := input.providerOptions(profile)
	options["connection"] = reference
	params, err := json.Marshal(options)
	if err != nil {
		return tracing.StartRequest{}, err
	}
	stopAt := time.Now().Add(duration)
	return tracing.StartRequest{
		Kind: xesession.RowKind, Profile: profile, Params: params, StopAt: &stopAt,
		Labels: map[string]string{"connection": id.String()},
	}, nil
}

const defaultTraceDuration = "5m"

// connectionTraceSchema describes connectionTraceInput to the form that starts
// a trace, in the order its properties are shown.
func connectionTraceSchema() *rpc.OpenAPISchema {
	schema := rpc.SchemaForStruct(connectionTraceInput{})
	events := make([]any, len(xetrace.SupportedEvents))
	for i, event := range xetrace.SupportedEvents {
		events[i] = event
	}
	fields := []struct {
		name, title, description string
		set                      func(*rpc.OpenAPISchema)
	}{
		{"database", "Database", "The connection's own when none is chosen", func(p *rpc.OpenAPISchema) { p.Extensions = map[string]any{"x-options": "databases"} }},
		{"minDuration", "Min duration", "Leave out statements faster than this", func(p *rpc.OpenAPISchema) {
			p.Format, p.Extensions = "duration", map[string]any{"x-suggestions": []string{"10ms", "100ms", "500ms", "1s", "5s", "30s"}}
		}},
		{"events", "Events", "Which events to capture; statements, calls, batches and errors when none is chosen", func(p *rpc.OpenAPISchema) { p.Items.Enum = events }},
		{"users", "Users", "Logins, with * as a wildcard", nil},
		{"apps", "Applications", "Client application names, with * as a wildcard", nil},
		{"hosts", "Hosts", "Client hosts, with * as a wildcard", nil},
		{"types", "Statement types", "Kinds of statement to keep", func(p *rpc.OpenAPISchema) {
			p.Items.Enum = []any{"SELECT", "INSERT", "UPDATE", "DELETE", "MERGE", "EXEC", "DML"}
		}},
		{"tables", "Tables", "Tables referenced, or a procedure's name, with * as a wildcard", nil},
		{"duration", "Capture for", "How long the trace runs unless it is stopped", func(p *rpc.OpenAPISchema) {
			p.Format, p.Default, p.Extensions = "duration", defaultTraceDuration, map[string]any{"x-suggestions": []string{"1m", "5m", "15m", "1h"}}
		}},
	}
	order := make([]string, len(fields))
	for i, field := range fields {
		property := schema.Properties[field.name]
		property.Title, property.Description = field.title, field.description
		if field.set != nil {
			field.set(property)
		}
		order[i] = field.name
	}
	schema.Extensions = map[string]any{"x-order": order}
	return schema
}

// startConnectionTrace starts a recorded capture. Only POST starts one;
// connection discovery remains read-only.
func (h *sessionHandler) startConnectionTrace(w http.ResponseWriter, r *http.Request, id string) {
	var input connectionTraceInput
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	duration, err := time.ParseDuration(cmp.Or(input.Duration, defaultTraceDuration))
	if err != nil || duration <= 0 {
		http.Error(w, "duration must be positive (for example 5m)", http.StatusBadRequest)
		return
	}
	reference, conn, ok := h.traceableConnection(w, r, id)
	if !ok {
		return
	}
	if conn.Type != models.ConnectionTypeSQLServer {
		http.Error(w, "XEvents tracing requires a SQL Server connection", http.StatusBadRequest)
		return
	}
	if h.traces == nil {
		http.Error(w, "this server records no traces, so it cannot trace a connection", http.StatusServiceUnavailable)
		return
	}
	request, err := input.startRequest(conn.ID, reference, duration)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if h.principal != nil {
		request.Principal = h.principal(r)
	}
	managed, err := h.traces.Start(h.sessionContext(r), request)
	switch {
	case err != nil && h.traceStartError != nil && h.traceStartError(w, r, err):
		return
	case err != nil:
		http.Error(w, err.Error(), sessionStartErrorStatus(err))
		return
	}
	h.writeLive(w, r, http.StatusCreated, managed.Session())
}

// traceableConnection resolves the connection id names, with the reference it
// was looked up by, once r may start a trace of it. A connection a caller may
// not trace is answered exactly as one that does not exist: a uuid names the
// virtual profile before anything is looked up, so it is authorized first; a
// name is authorized once it resolves to one.
func (h *sessionHandler) traceableConnection(w http.ResponseWriter, r *http.Request, id string) (string, *models.Connection, bool) {
	reference, notFound := id, fmt.Sprintf("connection %q not found", id)
	if parsed, err := uuid.Parse(id); err != nil {
		reference = "connection://" + id
		notFound = fmt.Sprintf("connection %q not found", reference)
	} else if h.refusal(r, connectionTraceProfile(parsed), ActionControl) != nil {
		http.Error(w, notFound, http.StatusNotFound)
		return "", nil, false
	}
	conn, err := dbcontext.HydrateConnectionByURL(h.ctx.Wrap(r.Context()), reference)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return "", nil, false
	}
	if h.refusal(r, connectionTraceProfile(conn.ID), ActionControl) != nil {
		http.Error(w, notFound, http.StatusNotFound)
		return "", nil, false
	}
	return reference, conn, true
}
