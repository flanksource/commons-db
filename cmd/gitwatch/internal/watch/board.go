package watch

import (
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/flanksource/commons/logger"

	"github.com/flanksource/commons-db/git/githubevents"
)

const (
	// maxRows is how many rows the view holds.
	maxRows = 500
	// behind is how many messages a browser can be late by before it is
	// disconnected. It connects again, and starts from a snapshot.
	behind = 256
)

// message is one server-sent event.
type message struct {
	name string
	data []byte
}

func newMessage(name string, value any) message {
	// Only plain structs are sent, which always encode.
	data, _ := json.Marshal(value)
	return message{name: name, data: data}
}

// snapshot is everything the view shows; the messages after it change it.
type snapshot struct {
	Rows     []Row    `json:"rows"`
	Overview Overview `json:"overview"`
}

type held struct {
	Row
	event githubevents.Event
	// checks are the checks of a check row by entity id.
	checks map[string]Check
}

// board holds what the view shows and tells every open view what changes.
type board struct {
	now func() time.Time

	mu       sync.Mutex
	rows     []*held // oldest first
	byKey    map[string]*held
	seen     map[string]bool // the deliveries applied
	ready    map[string]bool // the streams whose history is applied
	activity []activity
	last     time.Time
	overview Overview
	viewers  map[chan message]bool
}

func newBoard(now func() time.Time) *board {
	return &board{now: now, byKey: map[string]*held{}, seen: map[string]bool{}, ready: map[string]bool{}, viewers: map[chan message]bool{}}
}

// apply adds the events of stream to the rows. Its history is shown at once, when
// all of it is there.
func (b *board) apply(stream string, events []githubevents.Applied, current bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	changed := map[string]bool{}
	var order []Row
	for _, applied := range events {
		row, err := b.add(applied)
		if err != nil {
			logger.Errorf("gitwatch: %v", err)
		}
		if row != nil && !changed[row.Key] {
			changed[row.Key] = true
			order = append(order, row.Row)
		}
	}
	b.trim()
	if !b.ready[stream] {
		if current {
			b.ready[stream] = true
			b.send(newMessage("snapshot", b.snapshot()))
		}
		return
	}
	for i, row := range order {
		if held := b.byKey[row.Key]; held != nil {
			order[i] = held.Row
		}
	}
	if len(order) > 0 {
		b.send(newMessage("rows", order))
	}
}

// add is the row that applied changed, or nil when it changed none.
func (b *board) add(applied githubevents.Applied) (*held, error) {
	event := applied.Event
	if b.seen[event.ID] {
		return nil, nil
	}
	b.seen[event.ID] = true
	if event.ReceivedAt.After(b.last) {
		b.last = event.ReceivedAt
	}
	row, show, err := describe(applied)
	if err != nil || !show {
		return nil, err
	}
	target := b.byKey[row.Key]
	if target == nil {
		target = &held{Row: row}
		b.rows, b.byKey[row.Key] = append(b.rows, target), target
	}
	target.ChangedAt, target.event = event.ReceivedAt, event
	if row.Kind == RowCheck {
		if target.checks == nil {
			target.checks = map[string]Check{}
		}
		for _, entity := range applied.Changed {
			if entity.Check != nil && shown(*entity.Check) {
				target.checks[entity.ID] = checkOf(*entity.Check)
			}
		}
		target.setChecks(values(target.checks))
	}
	b.activity = append(b.activity, activity{at: event.ReceivedAt, repository: event.Repository, failed: row.Kind == RowCheck && target.Tone == ToneBad})
	return target, nil
}

func values[K comparable, V any](m map[K]V) []V {
	out := make([]V, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

// trim drops the oldest rows, a fifth over the limit at a time.
func (b *board) trim() {
	slices.SortStableFunc(b.rows, func(x, y *held) int { return x.At.Compare(y.At) })
	if len(b.rows) > maxRows+maxRows/5 {
		for _, row := range b.rows[:len(b.rows)-maxRows] {
			delete(b.byKey, row.Key)
		}
		b.rows = slices.Clone(b.rows[len(b.rows)-maxRows:])
	}
	old := b.now().Add(-activityWindow)
	b.activity = slices.DeleteFunc(b.activity, func(a activity) bool { return a.at.Before(old) })
}

func (b *board) snapshot() snapshot {
	out := snapshot{Rows: make([]Row, 0, len(b.rows)), Overview: b.overview}
	for _, row := range b.rows[max(0, len(b.rows)-maxRows):] {
		out.Rows = append(out.Rows, row.Row)
	}
	return out
}

// setOverview completes overview with what the board knows, and shows it.
func (b *board) setOverview(overview Overview) {
	b.mu.Lock()
	defer b.mu.Unlock()
	overview.Repositories = summarize(b.activity, b.now())
	if !b.last.IsZero() {
		last := b.last
		overview.LastEventAt = &last
	}
	if string(newMessage("", overview).data) == string(newMessage("", b.overview).data) {
		return
	}
	b.overview = overview
	b.send(newMessage("overview", overview))
}

// view is a new view's messages, the first of which is the snapshot, and the
// function that ends it. The channel is closed when the view falls behind.
func (b *board) view() (<-chan message, func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	messages := make(chan message, behind)
	messages <- newMessage("snapshot", b.snapshot())
	b.viewers[messages] = true
	return messages, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.drop(messages)
	}
}

func (b *board) drop(messages chan message) {
	if b.viewers[messages] {
		delete(b.viewers, messages)
		close(messages)
	}
}

func (b *board) send(m message) {
	for messages := range b.viewers {
		select {
		case messages <- m:
		default:
			b.drop(messages)
		}
	}
}

// event is the last event of the row with key.
func (b *board) event(key string) (githubevents.Event, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	row := b.byKey[key]
	if row == nil {
		return githubevents.Event{}, false
	}
	return row.event, true
}
