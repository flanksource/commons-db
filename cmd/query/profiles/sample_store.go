package profiles

import (
	"container/list"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons/text"
	"github.com/google/uuid"
)

const (
	// retainedSampleBudget bounds the memory every retained sample shares.
	retainedSampleBudget = 256 << 20
	// retainedSampleTTL is how long a sample nobody previews stays retained.
	// Each preview restarts it, so an author mid-edit keeps their sample.
	retainedSampleTTL = 30 * time.Minute
)

// errSampleExpired answers a sample id the store no longer holds, whether it
// expired, was evicted, or was issued by a server that has since restarted.
var errSampleExpired = errors.New("the sample has expired; run the sample again")

// SampleStore retains each sample's mapping input so the editor's mapping
// preview can name a sample by id instead of uploading its rows on every edit.
// The rows are the server's own output, often megabytes of documents, and
// posting them back was what pushed the preview over its request limit.
//
// Rows are kept as the JSON the sample response carried, which is exactly what
// a client used to post back: the preview maps the same float64 numbers and
// strings it always has, and the budget counts real bytes.
type SampleStore struct {
	mu      sync.Mutex
	budget  int
	ttl     time.Duration
	now     func() time.Time
	used    int
	order   *list.List
	entries map[string]*list.Element
}

type retainedSample struct {
	id      string
	rows    []byte
	expires time.Time
}

// NewSampleStore is the store a server's sample previews share. A server that
// builds a Service per request passes one through Options.Samples, or every
// sample it retains is gone before the mapping preview asks for it.
func NewSampleStore() *SampleStore {
	return newSampleStore(retainedSampleBudget, retainedSampleTTL)
}

func newSampleStore(budget int, ttl time.Duration) *SampleStore {
	return &SampleStore{budget: budget, ttl: ttl, now: time.Now, order: list.New(), entries: map[string]*list.Element{}}
}

func (s *SampleStore) retain(rows []query.Row) (string, error) {
	encoded, err := json.Marshal(rows)
	if err != nil {
		return "", fmt.Errorf("retain sample: %w", err)
	}
	if len(encoded) > s.budget {
		return "", fmt.Errorf("the sample's %s of rows exceeds the %s kept for previews; sample fewer rows",
			text.HumanizeBytes(len(encoded)), text.HumanizeBytes(s.budget))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	s.dropExpired(now)
	for s.used+len(encoded) > s.budget {
		s.remove(s.order.Back())
	}
	id := uuid.NewString()
	s.entries[id] = s.order.PushFront(&retainedSample{id: id, rows: encoded, expires: now.Add(s.ttl)})
	s.used += len(encoded)
	return id, nil
}

func (s *SampleStore) rows(id string) ([]query.Row, error) {
	s.mu.Lock()
	now := s.now()
	s.dropExpired(now)
	element, ok := s.entries[id]
	if !ok {
		s.mu.Unlock()
		return nil, errSampleExpired
	}
	sample := element.Value.(*retainedSample)
	sample.expires = now.Add(s.ttl)
	s.order.MoveToFront(element)
	encoded := sample.rows
	s.mu.Unlock()

	var rows []query.Row
	if err := json.Unmarshal(encoded, &rows); err != nil {
		return nil, fmt.Errorf("read retained sample %s: %w", id, err)
	}
	return rows, nil
}

// dropExpired removes expired samples from the back. Every read restarts the
// same TTL and moves its sample to the front, so the back always expires first.
func (s *SampleStore) dropExpired(now time.Time) {
	for back := s.order.Back(); back != nil && !now.Before(back.Value.(*retainedSample).expires); back = s.order.Back() {
		s.remove(back)
	}
}

func (s *SampleStore) remove(element *list.Element) {
	sample := s.order.Remove(element).(*retainedSample)
	delete(s.entries, sample.id)
	s.used -= len(sample.rows)
}
