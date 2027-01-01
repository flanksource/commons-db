package watch

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/flanksource/commons-db/git/githubevents"
	"github.com/flanksource/commons-db/types"
	"github.com/flanksource/commons-db/webhookauth"
)

// keepalive is how often to write to a stream that has nothing to say, so that
// one whose browser is gone ends.
const keepalive = 20 * time.Second

// Setup is what the first run needs to know.
type Setup struct {
	Secret string `json:"secret"`
	// WebhookURL is where to forward events to.
	WebhookURL string    `json:"webhookUrl"`
	StartedAt  time.Time `json:"startedAt"`
	// ReceivedAt is when the last event arrived since then, and RejectedAt when
	// one after it was refused because its secret did not match.
	ReceivedAt *time.Time `json:"receivedAt,omitempty"`
	RejectedAt *time.Time `json:"rejectedAt,omitempty"`
}

// deliveries remembers how the last webhooks were answered.
type deliveries struct {
	mu                 sync.Mutex
	received, rejected *time.Time
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (d *deliveries) watch(next http.Handler, now func() time.Time) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(answer, r)
		at := now()
		d.mu.Lock()
		defer d.mu.Unlock()
		switch {
		case answer.status < 300:
			d.received, d.rejected = &at, nil
		case answer.status == http.StatusUnauthorized:
			d.rejected = &at
		}
	})
}

// Handler serves ui and the API at port of this computer, and takes the webhooks.
func (w *Watch) Handler(port int, ui http.Handler) (http.Handler, error) {
	secret := types.EnvVar{ValueStatic: w.secret}
	verifier, err := webhookauth.New(webhookauth.Auth{Github: &webhookauth.Github{Token: secret}},
		webhookauth.Options{Resolve: func(value types.EnvVar) (string, error) { return value.ValueStatic, nil }})
	if err != nil {
		return nil, err
	}
	webhook, err := githubevents.NewHandler(githubevents.HandlerOptions{Verifier: verifier, Log: w.store, Now: w.options.Now})
	if err != nil {
		return nil, err
	}
	answered := &deliveries{}
	mux := http.NewServeMux()
	mux.Handle("POST /webhook", answered.watch(webhook, w.options.Now))
	mux.HandleFunc("GET /api/stream", w.stream)
	mux.HandleFunc("GET /api/event", w.event)
	mux.HandleFunc("GET /api/check-folders", w.checkFolders)
	mux.HandleFunc("GET /api/setup", func(out http.ResponseWriter, _ *http.Request) {
		answered.mu.Lock()
		defer answered.mu.Unlock()
		respond(out, Setup{Secret: w.secret, WebhookURL: fmt.Sprintf("http://localhost:%d/webhook", port), StartedAt: w.started, ReceivedAt: answered.received, RejectedAt: answered.rejected})
	})
	if err := cacheRoutes(mux, w.caches); err != nil {
		return nil, err
	}
	mux.Handle("GET /", ui)
	return local(port, mux), nil
}

// local refuses what other sites could make a browser send. They can point a name
// of theirs at this computer, and the page shows private repositories.
func local(port int, next http.Handler) http.Handler {
	var hosts []string
	for _, name := range []string{"localhost", "127.0.0.1"} {
		hosts = append(hosts, net.JoinHostPort(name, fmt.Sprint(port)))
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api := strings.HasPrefix(r.URL.Path, "/api/")
		if !slices.Contains(hosts, r.Host) || api && r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			http.Error(w, "gitwatch answers this computer only", http.StatusForbidden)
			return
		}
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

// stream sends a snapshot and then what changes. A browser that connects again
// gets another snapshot, so it misses nothing that the view still shows.
func (w *Watch) stream(out http.ResponseWriter, r *http.Request) {
	out.Header().Set("Content-Type", "text/event-stream")
	messages, end := w.board.view()
	defer end()
	control := http.NewResponseController(out)
	ticker := time.NewTicker(keepalive)
	defer ticker.Stop()
	for {
		var err error
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			_, err = fmt.Fprint(out, ": ping\n\n")
		case m, open := <-messages:
			if !open {
				return
			}
			_, err = fmt.Fprintf(out, "event: %s\ndata: %s\n\n", m.name, m.data)
		}
		if err != nil || control.Flush() != nil {
			return
		}
	}
}

// event is the last event of a row, as it is in the log.
func (w *Watch) event(out http.ResponseWriter, r *http.Request) {
	event, found := w.board.event(r.URL.Query().Get("row"))
	if !found {
		http.Error(out, "no such row", http.StatusNotFound)
		return
	}
	respond(out, event)
}

func respond(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}
