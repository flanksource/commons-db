// Package pollevents synthesizes chunklog events by listing a store on an
// interval and diffing each listing against the one before, for deployments
// with no pub/sub: a new t0 chunk is ChunkAdded, a new manifest is Compacted
// with the chunk it commits, and keys that disappeared are Compacted with
// Removed. The first listing is the baseline and announces nothing.
package pollevents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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
// until ctx ends, when it returns nil. A failed listing ends it with the error.
func (s *Subscriber) Subscribe(ctx context.Context, fn func(chunklog.Event), ready func()) error {
	previous, err := s.list(ctx)
	if err != nil {
		return unlessDone(ctx, err)
	}
	ready()
	ticker := time.NewTicker(s.options.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		current, err := s.list(ctx)
		if err != nil {
			return unlessDone(ctx, err)
		}
		events, err := s.diff(ctx, previous, current)
		if err != nil {
			return unlessDone(ctx, err)
		}
		for _, event := range events {
			fn(event)
		}
		previous = current
	}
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

// changes are one stream's differences between two listings.
type changes struct {
	chunks    []string
	manifests []chunklog.Event
	removed   []string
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
		if err := s.added(ctx, key, of); err != nil {
			return nil, err
		}
	}
	for _, key := range missingFrom(current, previous) {
		if ref, _, ok := s.parse(key); ok {
			of(ref).removed = append(of(ref).removed, key)
		}
	}
	return events(streams), nil
}

// added files a new key under its stream: a t0 chunk, or a manifest read for
// the chunk it commits. Other keys (tier chunks, floors) announce nothing.
func (s *Subscriber) added(ctx context.Context, key string, of func(chunklog.StreamRef) *changes) error {
	ref, dir, ok := s.parse(key)
	switch {
	case !ok:
	case dir == "t0" && strings.HasSuffix(key, ".ndjson"):
		of(ref).chunks = append(of(ref).chunks, key)
	case isTier(dir) && strings.HasSuffix(key, ".manifest.json"):
		event, found, err := s.manifest(ctx, ref, key)
		if err != nil {
			return err
		}
		if found {
			of(ref).manifests = append(of(ref).manifests, event)
		}
	}
	return nil
}

// manifest reads the commit at key. One superseded and deleted since the
// listing is not found, and its removal is announced by the next diff.
func (s *Subscriber) manifest(ctx context.Context, ref chunklog.StreamRef, key string) (chunklog.Event, bool, error) {
	body, err := s.options.Store.Get(ctx, key)
	if errors.Is(err, chunklog.ErrNotFound) {
		return chunklog.Event{}, false, nil
	}
	if err != nil {
		return chunklog.Event{}, false, fmt.Errorf("pollevents: read manifest %s: %w", key, err)
	}
	var manifest chunklog.Manifest
	err = json.NewDecoder(body).Decode(&manifest)
	if err = errors.Join(err, body.Close()); err != nil {
		return chunklog.Event{}, false, fmt.Errorf("pollevents: decode manifest %s: %w", key, err)
	}
	return chunklog.Event{
		Type: chunklog.Compacted, Stream: ref, Tier: manifest.Tier, Added: []string{manifest.Chunk},
		LastGseq: manifest.LastGseq, Nodes: manifest.Nodes,
	}, true, nil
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

func isTier(dir string) bool {
	tier, err := strconv.Atoi(strings.TrimPrefix(dir, "t"))
	return strings.HasPrefix(dir, "t") && err == nil && tier > 0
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

// events orders each stream's changes: new chunks, then commits, then removals.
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
		out = append(out, change.manifests...)
		if len(change.removed) > 0 {
			out = append(out, chunklog.Event{Type: chunklog.Compacted, Stream: ref, Removed: change.removed})
		}
	}
	return out
}
