package githubevents

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"time"

	"github.com/flanksource/commons/logger"

	"github.com/flanksource/commons-db/webhookauth"
)

// DefaultHost is the host of events when none is configured.
const DefaultHost = "github.com"

// answerWithin leaves GitHub, which gives up after ten seconds, time to read the
// answer.
const answerWithin = 8 * time.Second

// Log stores events durably. Append returns once they are as safe as the log
// makes them; storing an event again under its ID changes nothing.
type Log interface {
	Append(ctx context.Context, stream string, events []Event) error
}

// HandlerOptions configure NewHandler.
type HandlerOptions struct {
	// Verifier checks who sent a request, with the webhook's secret.
	Verifier *webhookauth.Verifier
	Log      Log
	// Host is the GitHub host that sends the webhooks; empty is DefaultHost.
	Host string
	Now  func() time.Time
}

// NewHandler receives webhooks: it answers 202 once an event is in the log, and
// 503 when it could not be stored, which GitHub lists as failed for Redelivery to
// ask for again. It stores no header but the event's name and id.
func NewHandler(options HandlerOptions) (http.Handler, error) {
	if options.Verifier == nil || options.Log == nil {
		return nil, errors.New("github events: a verifier and a log are required")
	}
	if options.Host == "" {
		options.Host = DefaultHost
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	return http.HandlerFunc(options.receive), nil
}

func (o HandlerOptions) receive(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "webhooks are posted", http.StatusMethodNotAllowed)
		return
	}
	body, err := o.Verifier.Verify(w, r)
	if err != nil {
		status := webhookauth.StatusOf(err)
		if status >= http.StatusInternalServerError {
			logger.Errorf("github events: %v", err)
		}
		http.Error(w, http.StatusText(status), status)
		return
	}
	if media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || media != "application/json" {
		http.Error(w, "set the webhook's content type to application/json", http.StatusUnsupportedMediaType)
		return
	}
	delivery := Delivery{ID: r.Header.Get("X-GitHub-Delivery"), Name: r.Header.Get("X-GitHub-Event"), Host: o.Host, ReceivedAt: o.Now()}
	if delivery.ID == "" || delivery.Name == "" || delivery.Name == ReconcileEvent {
		http.Error(w, "X-GitHub-Delivery and X-GitHub-Event must name the event", http.StatusBadRequest)
		return
	}
	event, err := Decode(delivery, body)
	if errors.Is(err, ErrNoAccount) {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), answerWithin)
	defer cancel()
	if err := o.Log.Append(ctx, event.Stream(), []Event{event}); err != nil {
		logger.Errorf("github events: store %s event %s: %v", event.Name, event.ID, err)
		w.Header().Set("Retry-After", "60")
		http.Error(w, "the event could not be stored", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}
