package sessions

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/tracing"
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
		"events": input.Events, "minDuration": input.MinDuration,
	}
	if database := strings.TrimSpace(input.Database); database != "" {
		options["databases"] = []string{database}
	}
	return options
}

func (input connectionTraceInput) startRequest(id uuid.UUID, reference string, duration time.Duration) (tracing.StartRequest, error) {
	profile := connectionTraceProfile(id)
	options := input.providerOptions(profile)
	options["connection"] = reference
	params, err := json.Marshal(options)
	if err != nil {
		return tracing.StartRequest{}, err
	}
	stopAt := time.Now().Add(duration)
	return tracing.StartRequest{Kind: "sql_xevent", SessionProfile: profile, Params: params, StopAt: &stopAt, Labels: map[string]string{"connection": id.String()}}, nil
}

func (h *sessionHandler) startConnectionTrace(w http.ResponseWriter, r *http.Request, id string) {
	var input connectionTraceInput
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	duration := 5 * time.Minute
	if input.Duration != "" {
		var err error
		duration, err = time.ParseDuration(input.Duration)
		if err != nil || duration <= 0 {
			http.Error(w, "duration must be positive (for example 5m)", http.StatusBadRequest)
			return
		}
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
		http.Error(w, "trace recording unavailable", http.StatusServiceUnavailable)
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
	if err != nil {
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
