package githubevents

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/flanksource/commons/logger"

	"github.com/flanksource/commons-db/git"
)

const (
	// redeliverWindow is how long GitHub keeps a delivery to send again.
	redeliverWindow = 3 * 24 * time.Hour
	// redeliverOverlap covers deliveries still being made at the last sweep.
	redeliverOverlap = 10 * time.Minute
)

// Deliveries are a webhook's deliveries, which *git.GitHubDeliveries reads of a
// GitHub App.
type Deliveries interface {
	List(ctx context.Context, since time.Time) ([]git.GitHubDelivery, error)
	Redeliver(ctx context.Context, id int64) error
}

// Redelivery asks GitHub to send the webhooks again that failed, which it never
// does by itself. One node runs it.
type Redelivery struct {
	Deliveries Deliveries
	// Elected says whether this node is the one to ask.
	Elected func() bool
	// Every is how often to look; zero is five minutes.
	Every time.Duration
	Now   func() time.Time

	swept time.Time
}

// Run sweeps until ctx ends.
func (r *Redelivery) Run(ctx context.Context) error {
	if r.Deliveries == nil || r.Elected == nil {
		return errors.New("github events: redelivery needs deliveries and an election")
	}
	every := r.Every
	if every == 0 {
		every = 5 * time.Minute
	}
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		if r.Elected() {
			if count, err := r.Sweep(ctx); err != nil && ctx.Err() == nil {
				logger.Errorf("github events: redeliver: %v", err)
			} else if count > 0 {
				logger.Infof("github events: asked for %d failed deliveries again", count)
			}
		} else {
			// Whoever swept meanwhile, this node starts over when it is elected.
			r.swept = time.Time{}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// Sweep asks for every delivery again none of whose attempts succeeded, and
// returns how many. The first sweep goes back as far as GitHub does.
func (r *Redelivery) Sweep(ctx context.Context) (int, error) {
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	started := now()
	since := started.Add(-redeliverWindow)
	if last := r.swept.Add(-redeliverOverlap); last.After(since) {
		since = last
	}
	attempts, err := r.Deliveries.List(ctx, since)
	if err != nil {
		return 0, err
	}
	delivered := map[string]bool{}
	latest := map[string]git.GitHubDelivery{}
	for _, attempt := range attempts {
		delivered[attempt.GUID] = delivered[attempt.GUID] || attempt.Succeeded()
		if held, ok := latest[attempt.GUID]; !ok || attempt.DeliveredAt.After(held.DeliveredAt) {
			latest[attempt.GUID] = attempt
		}
	}
	count := 0
	var errs []error
	for guid, attempt := range latest {
		if delivered[guid] {
			continue
		}
		if err := r.Deliveries.Redeliver(ctx, attempt.ID); err != nil {
			errs = append(errs, fmt.Errorf("delivery %s: %w", guid, err))
			continue
		}
		count++
	}
	// Left where it was on an error, so the next sweep covers what this one missed.
	if len(errs) == 0 {
		r.swept = started
	}
	return count, errors.Join(errs...)
}
