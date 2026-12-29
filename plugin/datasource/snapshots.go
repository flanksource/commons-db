package datasource

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/flanksource/commons-db/plugin"
)

// snapshotLife is how long an unread snapshot is kept.
const snapshotLife = 10 * time.Minute

// Snapshots pages a source that answers all its rows at once, so that every
// page of a read comes from the one answer and each fits a frame.
type Snapshots struct {
	mu   sync.Mutex
	held map[string]*snapshot
}

type snapshot struct {
	rows      []map[string]any
	truncated bool
	expire    *time.Timer
}

// Read answers the page request asks for, calling read for the first one.
func (s *Snapshots) Read(request ReadRequest, read func() (ReadResponse, error)) (ReadResponse, error) {
	if request.Cursor != "" {
		return s.resume(request)
	}
	whole, err := read()
	if err != nil {
		return ReadResponse{}, err
	}
	page, taken, err := s.page(whole.Rows, request)
	if err != nil {
		return ReadResponse{}, err
	}
	page.Truncated, page.Warnings = whole.Truncated, whole.Warnings
	if taken < len(whole.Rows) {
		id := rand.Text()
		page.Next = cursor(id, taken)
		s.hold(id, whole)
	}
	return page, nil
}

func (s *Snapshots) resume(request ReadRequest) (ReadResponse, error) {
	id, offset, _ := strings.Cut(request.Cursor, ":")
	start, err := strconv.Atoi(offset)
	s.mu.Lock()
	held := s.held[id]
	s.mu.Unlock()
	if held == nil || err != nil || start < 0 || start > len(held.rows) {
		return ReadResponse{}, plugin.Refuse(plugin.ReasonNotFound, "the cursor of this %s read has expired: read it again from the start", request.Table)
	}
	held.expire.Reset(snapshotLife)
	page, taken, err := s.page(held.rows[start:], request)
	if err != nil {
		return ReadResponse{}, err
	}
	page.Truncated = held.truncated
	if end := start + taken; end < len(held.rows) {
		page.Next = cursor(id, end)
	} else {
		s.drop(id)
	}
	return page, nil
}

// page is as many of rows as request's limit and a frame allow.
func (s *Snapshots) page(rows []map[string]any, request ReadRequest) (ReadResponse, int, error) {
	size, taken := 0, 0
	for taken < len(rows) && taken < request.Limit {
		encoded, err := json.Marshal(rows[taken])
		if err != nil {
			return ReadResponse{}, 0, fmt.Errorf("encode %s row %d: %w", request.Table, taken, err)
		}
		// Half a frame leaves room for the warnings beside the rows.
		if size += len(encoded) + 1; size > maxPageBytes/2 && taken > 0 {
			break
		}
		taken++
	}
	return ReadResponse{Rows: rows[:taken]}, taken, nil
}

func (s *Snapshots) hold(id string, whole ReadResponse) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held == nil {
		s.held = map[string]*snapshot{}
	}
	s.held[id] = &snapshot{rows: whole.Rows, truncated: whole.Truncated, expire: time.AfterFunc(snapshotLife, func() { s.drop(id) })}
}

func (s *Snapshots) drop(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if held := s.held[id]; held != nil {
		held.expire.Stop()
		delete(s.held, id)
	}
}

func cursor(id string, offset int) string { return id + ":" + strconv.Itoa(offset) }
