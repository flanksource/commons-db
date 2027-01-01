package githubevents_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/git/githubevents"
)

func TestGitHubEvents(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "GitHub Events Suite")
}

const (
	account = "gh.github.com.7"
	zero    = "0000000000000000000000000000000000000000"
)

var start = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

func at(seconds int) string {
	return start.Add(time.Duration(seconds) * time.Second).Format(time.RFC3339)
}

func sha(letter string) string { return strings.Repeat(letter, 40) }

type object = map[string]any

func repository(seconds int, edit ...object) object {
	out := object{"id": 1, "full_name": "acme/rules", "default_branch": "main", "visibility": "private", "private": true,
		"owner": object{"id": 7, "login": "acme"}, "updated_at": at(seconds), "pushed_at": start.Unix() + int64(seconds)}
	for _, fields := range edit {
		for name, value := range fields {
			out[name] = value
		}
	}
	return out
}

func pull(seconds int, edit ...object) object {
	out := object{"number": 5, "state": "open", "title": "change", "updated_at": at(seconds), "mergeable": nil,
		"user": object{"login": "sam"}, "head": object{"ref": "feature", "sha": sha("a"), "repo": object{"full_name": "acme/rules"}}, "base": object{"ref": "main", "sha": sha("b")}}
	for _, fields := range edit {
		for name, value := range fields {
			out[name] = value
		}
	}
	return out
}

func push(seconds int, before, after string) object {
	return object{"ref": "refs/heads/feature", "before": before, "after": after, "repository": repository(seconds)}
}

var deliveries int

// event is a webhook received seconds after start.
func event(name string, seconds int, body object) githubevents.Event {
	GinkgoHelper()
	data, err := json.Marshal(body)
	Expect(err).NotTo(HaveOccurred())
	deliveries++
	decoded, err := githubevents.Decode(githubevents.Delivery{ID: fmt.Sprintf("delivery-%d", deliveries), Name: name, Host: "github.com",
		ReceivedAt: start.Add(time.Duration(seconds) * time.Second)}, data)
	Expect(err).NotTo(HaveOccurred())
	return decoded
}

func fold(events ...githubevents.Event) *githubevents.State {
	GinkgoHelper()
	state := githubevents.NewState()
	for _, event := range events {
		_, err := state.Apply(event)
		Expect(err).NotTo(HaveOccurred())
	}
	return state
}

func encoded(value any) string {
	GinkgoHelper()
	data, err := json.Marshal(value)
	Expect(err).NotTo(HaveOccurred())
	return string(data)
}

// log is an in-memory Log and Feed.
type log struct {
	mu       sync.Mutex
	events   map[string][]githubevents.Event
	err      error
	snapshot *githubevents.State
	after    int
}

func newLog() *log { return &log{events: map[string][]githubevents.Event{}} }

func (l *log) Append(_ context.Context, stream string, events []githubevents.Event) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err != nil {
		return l.err
	}
	l.events[stream] = append(l.events[stream], events...)
	return nil
}

func (l *log) of(stream string) []githubevents.Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.events[stream])
}

func (l *log) Streams(context.Context) ([]string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for stream := range l.events {
		out = append(out, stream)
	}
	return out, nil
}

func (l *log) Snapshot(context.Context, string) (*githubevents.State, string, error) {
	state := githubevents.NewState()
	if l.snapshot != nil {
		if err := json.Unmarshal([]byte(encoded(l.snapshot)), state); err != nil {
			return nil, "", err
		}
	}
	return state, fmt.Sprint(l.after), nil
}

func (l *log) Tail(ctx context.Context, stream, cursor string, fn func(githubevents.Batch) error) error {
	var next int
	if _, err := fmt.Sscan(cursor, &next); err != nil {
		return err
	}
	for ctx.Err() == nil {
		events := l.of(stream)[next:]
		next += len(events)
		if err := fn(githubevents.Batch{Events: events, Current: true}); err != nil {
			return err
		}
		time.Sleep(time.Millisecond)
	}
	return nil
}
