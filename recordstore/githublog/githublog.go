// Package githublog keeps the GitHub events of git/githubevents in a chunklog, so
// that every node appends the webhooks it receives and every node reads them all.
package githublog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/flanksource/commons-db/git/githubevents"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/chunklog"
)

// Kind is the kind of the event rows.
const Kind = "github_event"

const (
	// Interval is how often to compact the log.
	Interval = 30 * time.Second
	// Expire is how long to keep its events.
	Expire = 30 * 24 * time.Hour
)

// batchSize bounds the events a feed hands over at once.
const batchSize = 500

// Register declares Kind. A delivery is stored once per node, by its id.
func Register(schemas *recordstore.Schemas) error {
	return schemas.Register(Kind, []query.ColumnDef{
		{Name: "id", Type: query.ColumnTypeString},
		{Name: "event", Type: query.ColumnTypeString},
		{Name: "action", Type: query.ColumnTypeString},
		{Name: "receivedAt", Type: query.ColumnTypeDateTime},
		{Name: "host", Type: query.ColumnTypeString},
		{Name: "ownerId", Type: query.ColumnTypeNumber},
		{Name: "owner", Type: query.ColumnTypeString},
		{Name: "installationId", Type: query.ColumnTypeNumber},
		{Name: "repositoryId", Type: query.ColumnTypeNumber},
		{Name: "repository", Type: query.ColumnTypeString},
		{Name: "sender", Type: query.ColumnTypeString},
		{Name: "payload", Type: query.ColumnTypeJSON},
	}, recordstore.KindOptions{Key: "id", Retention: recordstore.RetainRows, TimeColumn: "receivedAt", Compressed: []string{"payload"}})
}

// Tiers are the log's compaction: events are merged by the hour once they are an
// hour old, and by the day after a week, when their payloads are dropped. What the
// payloads said is in the snapshot (Snapshots) by then.
func Tiers() []chunklog.Tier {
	return []chunklog.Tier{
		{TargetBytes: 8 << 20},
		{After: time.Hour, Window: time.Hour},
		{After: 7 * 24 * time.Hour, Window: 24 * time.Hour, Fields: chunklog.FieldFilter{Drop: []string{"payload"}}},
	}
}

// Log appends events through a backend, usually a *chunklog.Writer, which by
// default returns once they are in the object store.
type Log struct{ Backend recordstore.Backend }

func (l Log) Append(ctx context.Context, stream string, events []githubevents.Event) error {
	_, err := recordstore.AppendTyped(ctx, l.Backend, stream, Kind, events)
	return err
}

// Feed reads the log for a githubevents.Projector.
type Feed struct {
	Reader    *chunklog.Reader
	Snapshots *Snapshots
}

func (f Feed) Streams(ctx context.Context) ([]string, error) {
	refs, err := f.Reader.Streams(ctx)
	if err != nil {
		return nil, err
	}
	var streams []string
	for _, ref := range refs {
		if ref.Kind == Kind {
			streams = append(streams, ref.Stream)
		}
	}
	return streams, nil
}

func (f Feed) Snapshot(ctx context.Context, stream string) (*githubevents.State, string, error) {
	snapshot, err := f.Snapshots.latest(ctx, stream)
	if err != nil {
		return nil, "", err
	}
	head, err := f.Reader.Head(ctx, chunklog.StreamRef{Kind: Kind, Stream: stream})
	if err != nil {
		return nil, "", err
	}
	// What expired after it is gone for everyone.
	return snapshot.State, chunklog.Cursor{Gseq: max(snapshot.Gseq, head.FloorGseq)}.Token(), nil
}

func (f Feed) Tail(ctx context.Context, stream, token string, fn func(githubevents.Batch) error) error {
	cursor, err := chunklog.ParseCursor(token)
	if err != nil {
		return err
	}
	var waiting []githubevents.Event
	flush := func(current bool) error {
		batch := githubevents.Batch{Events: waiting, Current: current}
		waiting = nil
		return fn(batch)
	}
	err = f.Reader.Tail(ctx, chunklog.StreamRef{Kind: Kind, Stream: stream}, cursor, func(row chunklog.Row, _ *chunklog.Cursor) error {
		event, err := decode(row)
		if err != nil {
			return err
		}
		if waiting = append(waiting, event); len(waiting) < batchSize {
			return nil
		}
		return flush(false)
	}, chunklog.CaughtUp(func() error { return flush(true) }))
	if errors.Is(err, recordstore.ErrPageCursorExpired) {
		return fmt.Errorf("%w: %w", githubevents.ErrExpired, err)
	}
	return err
}

func decode(row chunklog.Row) (githubevents.Event, error) {
	var event githubevents.Event
	if err := json.Unmarshal(row.Data, &event); err != nil {
		return event, fmt.Errorf("decode event %s/%d: %w", row.Seq.Node, row.Seq.Local, err)
	}
	return event, nil
}
