package githublog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"sync"
	"time"

	"github.com/flanksource/commons/logger"

	"github.com/flanksource/commons-db/git/githubevents"
	"github.com/flanksource/commons-db/lease"
	"github.com/flanksource/commons-db/recordstore/chunklog"
	"github.com/flanksource/commons-db/recordstore/compression"
)

const (
	// snapshotEvery is how much log a node may have to replay past a snapshot.
	// Rewriting the whole state on every pass would cost more than that.
	snapshotEvery  = 10 * time.Minute
	snapshotSuffix = ".json.zst"
	snapshotReads  = 8
)

// SnapshotOptions configure NewSnapshots.
type SnapshotOptions struct {
	Store  chunklog.Store
	Prefix string
	// Reader reads the log under Prefix.
	Reader *chunklog.Reader
	// Every is the least time between two snapshots of a stream; zero is ten
	// minutes.
	Every time.Duration
	// Retain is how long what ended stays in the state; zero is
	// githubevents.DefaultRetain.
	Retain time.Duration
	Now    func() time.Time
}

// Snapshots keep the state that a stream's compacted events fold to, so a node
// starts without replaying them, and events can expire. They are objects
//
//	<prefix>/_state/github_event/<stream>/<gseq>.json.zst
//
// named by the last event folded in, which a chunklog listing takes for no stream.
type Snapshots struct {
	options SnapshotOptions

	mu   sync.Mutex
	held map[string]held
}

type held struct {
	key      string
	snapshot snapshot
}

type snapshot struct {
	Gseq  int64               `json:"gseq"`
	At    time.Time           `json:"at"`
	State *githubevents.State `json:"state"`
}

func NewSnapshots(options SnapshotOptions) (*Snapshots, error) {
	if options.Store == nil || options.Reader == nil {
		return nil, errors.New("github log: snapshots need a store and a reader")
	}
	if options.Every == 0 {
		options.Every = snapshotEvery
	}
	if options.Retain == 0 {
		options.Retain = githubevents.DefaultRetain
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	return &Snapshots{options: options, held: map[string]held{}}, nil
}

func (s *Snapshots) dir(stream string) string {
	return path.Join(s.options.Prefix, "_state", Kind, stream) + "/"
}

// latest reads the newest snapshot of stream, or an empty one.
func (s *Snapshots) latest(ctx context.Context, stream string) (snapshot, error) {
	for range snapshotReads {
		keys, err := s.options.Store.List(ctx, s.dir(stream))
		if err != nil {
			return snapshot{}, err
		}
		if len(keys) == 0 {
			return snapshot{State: githubevents.NewState()}, nil
		}
		out, err := s.read(ctx, keys[len(keys)-1])
		// A newer one replaced it after the listing.
		if !errors.Is(err, chunklog.ErrNotFound) {
			return out, err
		}
	}
	return snapshot{}, fmt.Errorf("github log: snapshots of %s kept changing while read %d times", stream, snapshotReads)
}

func (s *Snapshots) read(ctx context.Context, key string) (out snapshot, err error) {
	body, err := s.options.Store.Get(ctx, key)
	if err != nil {
		return snapshot{}, err
	}
	defer func() { err = errors.Join(err, body.Close()) }()
	reader, err := compression.Zstd.NewReader(body)
	if err != nil {
		return snapshot{}, fmt.Errorf("github log: snapshot %s: %w", key, err)
	}
	defer func() { err = errors.Join(err, reader.Close()) }()
	if err := json.NewDecoder(reader).Decode(&out); err != nil {
		return snapshot{}, fmt.Errorf("github log: snapshot %s: %w", key, err)
	}
	if out.State == nil || out.State.Entities == nil {
		return snapshot{}, fmt.Errorf("github log: snapshot %s holds no state", key)
	}
	return out, nil
}

// Hook folds a stream's compacted events into its next snapshot: a PassHook for the
// log's compactor. Events expire only after the hooks ran, so none expires before
// it is folded in.
func (s *Snapshots) Hook(ctx context.Context, lock lease.Lease, ref chunklog.StreamRef) error {
	if ref.Kind != Kind {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	keys, err := s.options.Store.List(ctx, s.dir(ref.Stream))
	if err != nil {
		return err
	}
	from := held{snapshot: snapshot{State: githubevents.NewState()}}
	if len(keys) > 0 {
		from = s.held[ref.Stream]
		if newest := keys[len(keys)-1]; from.key != newest {
			from.key = newest
			if from.snapshot, err = s.read(ctx, newest); err != nil {
				return err
			}
		}
	}
	s.held[ref.Stream] = from
	head, err := s.options.Reader.Head(ctx, ref)
	if err != nil {
		return err
	}
	now := s.options.Now().UTC()
	if head.LastGseq <= from.snapshot.Gseq || now.Sub(from.snapshot.At) < s.options.Every {
		return nil
	}
	// The state is folded in place: when this fails it is read again.
	delete(s.held, ref.Stream)
	next, err := s.fold(ctx, ref, from.snapshot, head)
	if err != nil {
		return err
	}
	next.At = now
	next.State.Prune(now.Add(-s.options.Retain))
	key, err := s.write(ctx, lock, ref.Stream, next)
	if err != nil {
		return err
	}
	s.held[ref.Stream] = held{key: key, snapshot: next}
	for _, old := range keys {
		if old < key {
			if err := s.options.Store.Delete(ctx, old); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Snapshots) fold(ctx context.Context, ref chunklog.StreamRef, from snapshot, head chunklog.Head) (snapshot, error) {
	after := from.Gseq
	if after > 0 && after < head.FloorGseq {
		logger.Errorf("github log: %s: events %d to %d expired before they were folded into a snapshot", ref.Stream, after+1, head.FloorGseq)
		after = head.FloorGseq
	}
	next := snapshot{Gseq: head.LastGseq, State: from.State}
	err := s.options.Reader.ReadCommitted(ctx, ref, after, func(row chunklog.Row) error {
		event, err := decode(row)
		if err != nil {
			return err
		}
		if _, err := next.State.Apply(event); err != nil {
			// A projector passes over it too.
			logger.Errorf("github log: %s: passing over an event: %v", ref.Stream, err)
		}
		next.Gseq = max(next.Gseq, row.Seq.Global)
		return nil
	})
	return next, err
}

// write stores next unless there is one of its name, which a rival folded from the
// same events.
func (s *Snapshots) write(ctx context.Context, lock lease.Lease, stream string, next snapshot) (string, error) {
	var data bytes.Buffer
	writer, err := compression.Zstd.NewWriter(&data)
	if err != nil {
		return "", err
	}
	if err := errors.Join(json.NewEncoder(writer).Encode(next), writer.Close()); err != nil {
		return "", err
	}
	if err := lock.Err(); err != nil {
		return "", fmt.Errorf("github log: lease lost before the snapshot: %w", err)
	}
	key := s.dir(stream) + fmt.Sprintf("%019d%s", next.Gseq, snapshotSuffix)
	_, err = chunklog.Commit(ctx, s.options.Store, key, data.Bytes())
	return key, err
}
