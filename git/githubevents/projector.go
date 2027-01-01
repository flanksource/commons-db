package githubevents

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/flanksource/commons/logger"

	"github.com/flanksource/commons-db/git"
)

// ErrExpired is a cursor behind what the log still holds.
var ErrExpired = errors.New("the events after the cursor have expired")

// DefaultRetain is how long what ended stays in the caches and snapshots.
const DefaultRetain = 30 * 24 * time.Hour

// Batch is what a Feed read at once.
type Batch struct {
	Events []Event
	// Current says that the log held nothing more when it was read.
	Current bool
}

// Feed reads the log that a Log writes.
type Feed interface {
	// Streams lists the streams of the log.
	Streams(ctx context.Context) ([]string, error)
	// Snapshot is the state folded from a stream's first events and the cursor
	// after them; an empty state and cursor when there is none.
	Snapshot(ctx context.Context, stream string) (*State, string, error)
	// Tail calls fn with the events after cursor and then as they come, until ctx
	// ends or fn fails. It fails with ErrExpired when it cannot give all of them.
	Tail(ctx context.Context, stream, cursor string, fn func(Batch) error) error
}

// Applied is an event and the entities it changed.
type Applied struct {
	Event   Event
	Changed []Entity
}

// ProjectorOptions configure NewProjector.
type ProjectorOptions struct {
	Feed   Feed
	Caches *Caches
	// Reconciler reads what events leave open; nil leaves it open.
	Reconciler *Reconciler
	// PullRequest hears of every pull request that changed once the projector is
	// current, such as to apply it to a git/pullrequests collection. An error is
	// logged.
	PullRequest func(ctx context.Context, repository Repository, pull git.PullRequest) error
	// Applied hears of the events of every batch in the order of the log, the ones
	// before the projector was current included, and whether the caches now show
	// all of it. Streams call it at the same time, and one that failed starts again
	// from its snapshot, which repeats events.
	Applied func(stream string, events []Applied, current bool)
	// Discover is how often to look for the streams of new accounts; zero is a
	// minute.
	Discover time.Duration
	// Lag is how long ago the log must have been read for a stream to be Live;
	// zero is a minute.
	Lag time.Duration
	// Retain is how long what ended stays; zero is DefaultRetain.
	Retain time.Duration
	Now    func() time.Time
}

// Projector keeps Caches current with a Feed.
type Projector struct {
	options ProjectorOptions

	mu      sync.Mutex
	current map[string]time.Time
}

func NewProjector(options ProjectorOptions) (*Projector, error) {
	if options.Feed == nil || options.Caches == nil {
		return nil, errors.New("github events: a projector needs a feed and caches")
	}
	for value, fallback := range map[*time.Duration]time.Duration{&options.Discover: time.Minute, &options.Lag: time.Minute, &options.Retain: DefaultRetain} {
		if *value == 0 {
			*value = fallback
		}
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	return &Projector{options: options, current: map[string]time.Time{}}, nil
}

// Live says whether the caches of stream are current with the log. Webhooks that
// GitHub failed to deliver are not in the log, so callers should still poll, only
// less often.
func (p *Projector) Live(stream string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	at, ok := p.current[stream]
	return ok && p.options.Now().Sub(at) <= p.options.Lag
}

// Run projects every stream until ctx ends.
func (p *Projector) Run(ctx context.Context) {
	var workers sync.WaitGroup
	defer workers.Wait()
	following := map[string]bool{}
	ticker := time.NewTicker(p.options.Discover)
	defer ticker.Stop()
	for {
		streams, err := p.options.Feed.Streams(ctx)
		if err != nil && ctx.Err() == nil {
			logger.Errorf("github events: list the accounts: %v", err)
		}
		for _, stream := range streams {
			if !following[stream] {
				following[stream] = true
				workers.Go(func() { p.follow(ctx, stream) })
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// follow projects stream until ctx ends, from a snapshot again whenever it fails.
func (p *Projector) follow(ctx context.Context, stream string) {
	for ctx.Err() == nil {
		err := p.project(ctx, stream)
		if ctx.Err() != nil {
			return
		}
		logger.Errorf("github events: follow %s, trying again: %v", stream, err)
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

// projection is one stream being projected.
type projection struct {
	*Projector
	stream string
	state  *State
	// open are the keys of the entities the API may have to be asked about.
	open map[string]bool
	// caughtUp is set once the state held everything in the log. Until then the
	// caches keep the rows they had: an older state would take back newer ones.
	caughtUp bool
	pruned   time.Time
}

func (p *Projector) project(ctx context.Context, stream string) error {
	state, cursor, err := p.options.Feed.Snapshot(ctx, stream)
	if err != nil {
		return fmt.Errorf("read the snapshot: %w", err)
	}
	to := &projection{Projector: p, stream: stream, state: state, open: map[string]bool{}, pruned: p.options.Now()}
	return p.options.Feed.Tail(ctx, stream, cursor, func(batch Batch) error { return to.apply(ctx, batch) })
}

func (p *projection) apply(ctx context.Context, batch Batch) error {
	var applied []Applied
	for _, event := range batch.Events {
		changed, err := p.state.Apply(event)
		if err != nil {
			// The same on every node, and no retry would help.
			logger.Errorf("github events: %s: passing over an event: %v", p.stream, err)
			continue
		}
		applied = append(applied, Applied{Event: event, Changed: changed})
		if !p.caughtUp {
			continue
		}
		if err := p.show(ctx, changed); err != nil {
			return err
		}
	}
	if batch.Current {
		if err := p.caughtUpTo(ctx); err != nil {
			return err
		}
	}
	if p.options.Applied != nil {
		p.options.Applied(p.stream, applied, batch.Current)
	}
	return nil
}

// caughtUpTo brings the caches up to date once everything in the log is applied.
func (p *projection) caughtUpTo(ctx context.Context) error {
	now := p.options.Now()
	if !p.caughtUp {
		p.state.Prune(now.Add(-p.options.Retain))
		if err := p.show(ctx, slices.Collect(maps.Values(p.state.Entities))); err != nil {
			return err
		}
		if err := p.options.Caches.sweep(ctx, p.stream, p.state); err != nil {
			return fmt.Errorf("remove rows of an earlier process: %w", err)
		}
		p.caughtUp = true
	}
	if now.Sub(p.pruned) >= time.Hour {
		if err := p.show(ctx, p.state.Prune(now.Add(-p.options.Retain))); err != nil {
			return err
		}
		p.pruned = now
	}
	p.mu.Lock()
	p.current[p.stream] = now
	p.mu.Unlock()
	p.ask()
	return nil
}

// show updates the caches for entities of the state that changed.
func (p *projection) show(ctx context.Context, changed []Entity) error {
	shown := slices.Clone(changed)
	for _, entity := range changed {
		if entity.Kind == KindGrant && p.caughtUp {
			shown = append(shown, p.state.OfRepository(entity.RepositoryID)...)
		}
	}
	if err := p.options.Caches.show(ctx, p.stream, p.state, shown); err != nil {
		return err
	}
	for _, entity := range shown {
		if entity.open() {
			p.open[entity.key()] = true
		}
	}
	for _, entity := range changed {
		p.tell(ctx, entity)
	}
	return nil
}

// tell passes a changed pull request on, unless this is still catching up.
func (p *projection) tell(ctx context.Context, entity Entity) {
	if p.options.PullRequest == nil || entity.PullRequest == nil || !p.caughtUp || !p.state.Visible(entity) {
		return
	}
	repository, ok := p.state.Repository(entity.RepositoryID)
	if !ok {
		return
	}
	if err := p.options.PullRequest(ctx, repository, *entity.PullRequest); err != nil {
		logger.Errorf("github events: pass on pull request %s#%d: %v", repository.FullName, entity.PullRequest.Number, err)
	}
}

// ask has the reconciler read what is still open, now that every event is in.
func (p *projection) ask() {
	if p.options.Reconciler == nil {
		return
	}
	var refs []Ref
	for key := range p.open {
		entity, held := p.state.Entities[key]
		if !held || !entity.open() {
			delete(p.open, key)
		} else if ref, ok := p.state.ref(entity); ok {
			refs = append(refs, ref)
		}
	}
	p.options.Reconciler.Want(p.stream, refs)
}
