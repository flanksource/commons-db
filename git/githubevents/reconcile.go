package githubevents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/flanksource/commons/logger"

	"github.com/flanksource/commons-db/git"
)

// Source reads what webhooks do not say. Something GitHub does not know is a
// *git.APIError with status 404.
type Source interface {
	PullRequest(ctx context.Context, repository string, number int) (git.PullRequest, error)
	// BranchTip is the commit a branch is at, or false when there is no such branch.
	BranchTip(ctx context.Context, repository, branch string) (string, bool, error)
}

// reconciled is the payload of a ReconcileEvent.
type reconciled struct {
	Entities []Entity `json:"entities"`
}

// ReconcilerOptions configure NewReconciler.
type ReconcilerOptions struct {
	Source Source
	Log    Log
	// Elected says whether this node is the one to read. The others drop what
	// they are asked for: the elected one sees the same events.
	Elected func() bool
	// Delay is how long to gather what to read, so that a burst of events about
	// one thing costs one read; zero is two seconds.
	Delay time.Duration
	// Attempts is how often to try a read that fails; zero is 5.
	Attempts int
	Now      func() time.Time
}

// askAgain is how long something asked for is not read a second time. The answer
// is an event, which takes a moment to come back.
const askAgain = 10 * time.Minute

var errUnchecked = errors.New("GitHub is still working out whether it can be merged")

// Reconciler reads what events leave open from the API, and appends what it
// finds to the log for every node.
type Reconciler struct {
	options ReconcilerOptions

	mu     sync.Mutex
	wanted map[want]int
	asked  map[want]time.Time
	wake   chan struct{}
}

type want struct {
	stream string
	ref    Ref
}

func NewReconciler(options ReconcilerOptions) (*Reconciler, error) {
	if options.Source == nil || options.Log == nil || options.Elected == nil {
		return nil, errors.New("github events: a reconciler needs a source, a log and an election")
	}
	if options.Delay == 0 {
		options.Delay = 2 * time.Second
	}
	if options.Attempts == 0 {
		options.Attempts = 5
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	return &Reconciler{options: options, wanted: map[want]int{}, asked: map[want]time.Time{}, wake: make(chan struct{}, 1)}, nil
}

// Want asks for refs of stream's account to be read. Asking again for the same
// does nothing for a while.
func (r *Reconciler) Want(stream string, refs []Ref) {
	if len(refs) == 0 || !r.options.Elected() {
		return
	}
	now := r.options.Now()
	r.mu.Lock()
	maps.DeleteFunc(r.asked, func(_ want, at time.Time) bool { return now.Sub(at) >= askAgain })
	added := false
	for _, ref := range refs {
		if w := (want{stream, ref}); r.asked[w].IsZero() {
			r.asked[w], r.wanted[w], added = now, 0, true
		}
	}
	r.mu.Unlock()
	if !added {
		return
	}
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Run reads what is wanted until ctx ends.
func (r *Reconciler) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.wake:
		}
		timer := time.NewTimer(r.options.Delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		r.readAll(ctx)
	}
}

func (r *Reconciler) readAll(ctx context.Context) {
	r.mu.Lock()
	wanted := r.wanted
	r.wanted = map[want]int{}
	r.mu.Unlock()
	for w, failed := range wanted {
		err := r.read(ctx, w, failed+1 >= r.options.Attempts)
		if err == nil || ctx.Err() != nil {
			continue
		}
		failed++
		if failed >= r.options.Attempts {
			logger.Errorf("github events: gave up reading %s of %s after %d attempts: %v", w.ref.Kind, w.ref.Repository, failed, err)
			continue
		}
		if !errors.Is(err, errUnchecked) {
			logger.Warnf("github events: read %s of %s: %v", w.ref.Kind, w.ref.Repository, err)
		}
		r.mu.Lock()
		r.wanted[w] = max(failed, r.wanted[w])
		r.mu.Unlock()
		select {
		case r.wake <- struct{}{}:
		default:
		}
	}
}

// read appends what the API says of w. On its last attempt it takes a pull request
// whose mergeability GitHub still does not know.
func (r *Reconciler) read(ctx context.Context, w want, last bool) error {
	at := r.options.Now().UTC()
	var entity Entity
	switch w.ref.Kind {
	case KindPullRequest:
		pull, err := r.options.Source.PullRequest(ctx, w.ref.Repository, w.ref.Number)
		if isNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if !last && pull.State == git.PullRequestOpen && unchecked(pull) {
			return errUnchecked
		}
		entity = pullEntity(w.ref.RepositoryID, pull, fromAPI, at)
	case KindBranch:
		sha, exists, err := r.options.Source.BranchTip(ctx, w.ref.Repository, w.ref.Name)
		if err != nil {
			return err
		}
		if !exists {
			sha = zeroSHA
		}
		entity = readBranch(w.ref.RepositoryID, w.ref.Name, sha, at)
	default:
		return fmt.Errorf("%s is not read from the API", w.ref.Kind)
	}
	return logRead(ctx, r.options.Log, w.stream, at, []Entity{entity})
}

// readBranch is a branch as the API showed it at at. A push in the second of the
// read may have followed it, and wins.
func readBranch(repository int64, name, sha string, at time.Time) Entity {
	entity := branchEntity(repository, name, sha)
	entity.Version, entity.At = Version{at.Unix() - 1, 1}, at
	return entity
}

// perEvent bounds the entities of one reconcile event.
const perEvent = 200

// logRead appends what the API said at at.
func logRead(ctx context.Context, log Log, stream string, at time.Time, entities []Entity) error {
	var events []Event
	for part := range slices.Chunk(entities, perEvent) {
		payload, err := json.Marshal(reconciled{Entities: part})
		if err != nil {
			return err
		}
		events = append(events, Event{ID: uuid.NewString(), Name: ReconcileEvent, ReceivedAt: at, Payload: payload})
	}
	if len(events) == 0 {
		return nil
	}
	return log.Append(ctx, stream, events)
}

func isNotFound(err error) bool {
	var apiErr *git.APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound
}
