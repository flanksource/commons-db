package githubevents

import (
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/flanksource/commons-db/git"
)

// State is everything one stream's events say. It is a fold of them that does
// not depend on their order or on repeats, and encodes as JSON for a snapshot.
type State struct {
	Entities map[string]Entity `json:"entities"`
}

// NewState is the state before any event.
func NewState() *State { return &State{Entities: map[string]Entity{}} }

// Apply folds event into the state and returns the entities it changed. An event
// that cannot be decoded changes nothing.
func (s *State) Apply(event Event) ([]Entity, error) {
	said, err := entities(event)
	if err != nil {
		return nil, err
	}
	var changed []Entity
	for _, incoming := range said {
		if incoming.Kind != KindRepository && s.Entities[repositoryKey(incoming.RepositoryID)].Deleted {
			continue
		}
		key := incoming.key()
		merged := incoming
		if held, found := s.Entities[key]; found {
			if merged = merge(held, incoming); encode(merged) == encode(held) {
				continue
			}
		}
		s.Entities[key] = merged
		changed = append(changed, merged)
		if merged.Kind == KindRepository && merged.Deleted {
			changed = append(changed, s.dropRepository(merged)...)
		}
	}
	return changed, nil
}

// dropRepository removes what belongs to a deleted repository, whose tombstone
// keeps later events of it out.
func (s *State) dropRepository(repository Entity) []Entity {
	var dropped []Entity
	for _, entity := range s.OfRepository(repository.RepositoryID) {
		if entity.Kind != KindRepository {
			delete(s.Entities, entity.key())
			entity.Deleted, entity.Version, entity.At = true, final, repository.At
			dropped = append(dropped, entity)
		}
	}
	return dropped
}

// Prune forgets what ended before before, and returns it: tombstones, checks and
// pull requests that are not open. GitHub redelivers for three days, so before
// must be longer ago. A deleted repository is remembered for good.
func (s *State) Prune(before time.Time) []Entity {
	var pruned []Entity
	for key, entity := range s.Entities {
		ended := entity.Deleted || entity.Kind == KindCheck || entity.PullRequest != nil && entity.PullRequest.State != git.PullRequestOpen
		if ended && entity.Kind != KindRepository && entity.At.Before(before) {
			delete(s.Entities, key)
			pruned = append(pruned, entity)
		}
	}
	return pruned
}

// OfRepository is the repository with id and everything in it, tombstones included.
func (s *State) OfRepository(id int64) []Entity {
	return slices.DeleteFunc(slices.Collect(maps.Values(s.Entities)), func(e Entity) bool { return e.RepositoryID != id })
}

// Visible says whether a cache shows e: it exists, and the App was not taken away
// from its repository, after which nothing would keep it current.
func (s *State) Visible(e Entity) bool {
	if held, ok := s.Entities[e.key()]; !ok || held.Deleted {
		return false
	}
	return !s.Entities[string(KindGrant)+"/"+strconv.FormatInt(e.RepositoryID, 10)].Deleted
}

// Repository is the repository with id, if it is known and visible.
func (s *State) Repository(id int64) (Repository, bool) {
	entity, ok := s.Entities[repositoryKey(id)]
	if !ok || !s.Visible(entity) {
		return Repository{}, false
	}
	return *entity.Repository, true
}

// Ref is an entity to read from the API because of what Version left open.
type Ref struct {
	Kind         Kind
	Version      Version
	RepositoryID int64
	// Repository is its full name as last seen.
	Repository string
	// Number is a pull request's, and Name a branch's.
	Number int
	Name   string
}

// ref is how to read e, when something about it is open and the API can tell.
func (s *State) ref(e Entity) (Ref, bool) {
	repository, known := s.Repository(e.RepositoryID)
	if !known || !e.open() {
		return Ref{}, false
	}
	ref := Ref{Kind: e.Kind, Version: e.Version, RepositoryID: e.RepositoryID, Repository: repository.FullName}
	switch {
	case e.PullRequest != nil:
		ref.Number = e.PullRequest.Number
	case e.Branch != nil:
		ref.Name = e.Branch.Name
	default:
		return Ref{}, false
	}
	return ref, true
}
