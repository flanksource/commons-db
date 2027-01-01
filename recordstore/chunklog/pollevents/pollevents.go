// Package pollevents synthesizes chunklog events by listing a store on an
// interval and diffing each listing against the one before, for deployments
// with no pub/sub: a new t0 chunk is ChunkAdded, a new head is Compacted with
// the chunks it added, and chunks that disappeared are Compacted with Removed.
// The first listing is the baseline and announces nothing.
package pollevents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/chunklog"
)

// Options configures a poll subscriber.
type Options struct {
	Store chunklog.Store
	// Prefix is the chunklog prefix the writers and compactors use.
	Prefix   string
	Interval time.Duration
	// RetryFor is how long a subscription outlasts a store that fails; zero is
	// chunklog.DefaultRetryFor.
	RetryFor time.Duration
}

// Subscriber is a chunklog.Subscriber that polls a store.
type Subscriber struct{ options Options }

var _ chunklog.Subscriber = (*Subscriber)(nil)

// New validates options and returns a poll subscriber.
func New(options Options) (*Subscriber, error) {
	if options.Store == nil {
		return nil, errors.New("pollevents: a store is required")
	}
	if options.Interval <= 0 {
		return nil, fmt.Errorf("pollevents: interval must be positive, got %s", options.Interval)
	}
	return &Subscriber{options: options}, nil
}

// Subscribe lists the store every interval and delivers the changes to fn
// until ctx ends, when it returns nil. It fails when the first listing does, or
// when later ones fail for RetryFor.
func (s *Subscriber) Subscribe(ctx context.Context, fn func(chunklog.Event), ready func()) error {
	previous, err := s.list(ctx)
	if err != nil {
		return unlessDone(ctx, err)
	}
	ready()
	retry := chunklog.Retry{Name: "pollevents", For: s.options.RetryFor}
	ticker := time.NewTicker(s.options.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		current, events, err := s.poll(ctx, previous)
		if err != nil {
			if err := retry.Wait(ctx, err); err != nil {
				return unlessDone(ctx, err)
			}
			continue
		}
		retry.Succeeded()
		for _, event := range events {
			fn(event)
		}
		previous = current
	}
}

// poll lists the store and returns the listing with what changed since previous.
func (s *Subscriber) poll(ctx context.Context, previous map[string]struct{}) (map[string]struct{}, []chunklog.Event, error) {
	current, err := s.list(ctx)
	if err != nil {
		return nil, nil, err
	}
	events, err := s.diff(ctx, previous, current)
	return current, events, err
}

func unlessDone(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return nil
	}
	return err
}

func (s *Subscriber) root() string {
	if s.options.Prefix == "" {
		return ""
	}
	return strings.TrimSuffix(s.options.Prefix, "/") + "/"
}

func (s *Subscriber) list(ctx context.Context) (map[string]struct{}, error) {
	keys, err := s.options.Store.List(ctx, s.root())
	if err != nil {
		return nil, fmt.Errorf("pollevents: %w", err)
	}
	set := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		set[key] = struct{}{}
	}
	return set, nil
}

// changes are one stream's differences between two listings. head is the key of
// its latest new head, since the number of the one before, and commit the event
// read from it.
type changes struct {
	chunks  []string
	head    string
	since   int64
	commit  *chunklog.Event
	removed []string
}

func (s *Subscriber) diff(ctx context.Context, previous, current map[string]struct{}) ([]chunklog.Event, error) {
	streams := map[chunklog.StreamRef]*changes{}
	of := func(ref chunklog.StreamRef) *changes {
		if streams[ref] == nil {
			streams[ref] = &changes{}
		}
		return streams[ref]
	}
	for _, key := range missingFrom(previous, current) {
		ref, dir, ok := s.parse(key)
		switch {
		case !ok:
		case dir == "t0" && strings.HasSuffix(key, ".ndjson"):
			of(ref).chunks = append(of(ref).chunks, key)
		case dir == "head":
			of(ref).head = key
		}
	}
	for _, key := range missingFrom(current, previous) {
		if ref, dir, ok := s.parse(key); ok && isChunkDir(dir) {
			of(ref).removed = append(of(ref).removed, key)
		}
	}
	for key := range previous {
		ref, dir, ok := s.parse(key)
		if change := streams[ref]; ok && dir == "head" && change != nil {
			n, err := strconv.ParseInt(strings.TrimSuffix(path.Base(key), ".json"), 10, 64)
			if err != nil {
				return nil, fmt.Errorf("pollevents: head %s: %w", key, err)
			}
			change.since = max(change.since, n)
		}
	}
	for ref, change := range streams {
		if err := s.readCommit(ctx, ref, change); err != nil {
			return nil, err
		}
	}
	return events(streams), nil
}

// readCommit reads change's head for the chunks committed since the one before.
// One superseded and deleted since the listing is skipped: the head that
// superseded it is in the next.
func (s *Subscriber) readCommit(ctx context.Context, ref chunklog.StreamRef, change *changes) error {
	if change.head == "" {
		return nil
	}
	body, err := s.options.Store.Get(ctx, change.head)
	if errors.Is(err, chunklog.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("pollevents: read head %s: %w", change.head, err)
	}
	var head chunklog.StreamHead
	err = json.NewDecoder(body).Decode(&head)
	if err = errors.Join(err, body.Close()); err != nil {
		return fmt.Errorf("pollevents: decode head %s: %w", change.head, err)
	}
	event := chunklog.Event{Type: chunklog.Compacted, Stream: ref, LastGseq: head.LastGseq, Nodes: head.NodeSeqs()}
	for _, chunk := range head.AddedSince(change.since) {
		event.Added = append(event.Added, chunk.Key)
		event.Tier = max(event.Tier, chunk.Tier)
	}
	change.commit = &event
	return nil
}

// parse is the stream and directory of <prefix>/<kind>/<stream>/<dir>/<name>.
func (s *Subscriber) parse(key string) (chunklog.StreamRef, string, bool) {
	parts := strings.Split(strings.TrimPrefix(key, s.root()), "/")
	if len(parts) != 4 {
		return chunklog.StreamRef{}, "", false
	}
	ref := chunklog.StreamRef{Kind: parts[0], Stream: parts[1]}
	if recordstore.ValidateKind(ref.Kind) != nil || recordstore.ValidateStream(ref.Stream) != nil {
		return chunklog.StreamRef{}, "", false
	}
	return ref, parts[2], true
}

// isChunkDir reports whether dir holds a tier's chunks, interim ones included.
func isChunkDir(dir string) bool {
	tier, err := strconv.Atoi(strings.TrimPrefix(dir, "t"))
	return strings.HasPrefix(dir, "t") && err == nil && tier >= 0
}

// missingFrom is the keys of in that from lacks, sorted.
func missingFrom(from, in map[string]struct{}) []string {
	var keys []string
	for key := range in {
		if _, ok := from[key]; !ok {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

// events orders each stream's changes: new chunks, then the commit, then removals.
func events(streams map[chunklog.StreamRef]*changes) []chunklog.Event {
	var out []chunklog.Event
	refs := slices.SortedFunc(maps.Keys(streams), func(a, b chunklog.StreamRef) int {
		return strings.Compare(a.String(), b.String())
	})
	for _, ref := range refs {
		change := streams[ref]
		if len(change.chunks) > 0 {
			out = append(out, chunklog.Event{Type: chunklog.ChunkAdded, Stream: ref, Added: change.chunks})
		}
		if change.commit != nil {
			out = append(out, *change.commit)
		}
		if len(change.removed) > 0 {
			out = append(out, chunklog.Event{Type: chunklog.Compacted, Stream: ref, Removed: change.removed})
		}
	}
	return out
}
