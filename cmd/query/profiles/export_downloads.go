package profiles

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"sync"
	"time"
)

const (
	// unclaimedExport is how long a prepared export waits for its download,
	// and finishedExport how long its outcome can be asked for.
	unclaimedExport = time.Minute
	finishedExport  = 10 * time.Minute
	maxExports      = 200

	ExportWaiting = "waiting"
	ExportRunning = "running"
	ExportDone    = "done"
	ExportFailed  = "failed"
)

// ExportStatus is how far an export is, for the page that started it: a
// browser's own download tells the page nothing.
type ExportStatus struct {
	State string `json:"state"`
	Rows  int    `json:"rows"`
	// Truncated reports a file that stops short of the rows asked for.
	Truncated bool   `json:"truncated,omitempty"`
	Error     string `json:"error,omitempty"`
}

type exportDownload[T any] struct {
	owner   string
	request T
	status  ExportStatus
	expires time.Time
}

// ExportDownloads are the exports under way, by id. Request is what an export
// prepared ahead of its download needs to run.
type ExportDownloads[T any] struct {
	mu   sync.Mutex
	byID map[string]*exportDownload[T]
}

// Add prepares an export for the one download Claim starts. Owner is what the
// id may be used on.
func (d *ExportDownloads[T]) Add(id, owner string, request T) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := time.Now()
	maps.DeleteFunc(d.byID, func(_ string, download *exportDownload[T]) bool {
		return download.status.State != ExportRunning && now.After(download.expires)
	})
	if len(d.byID) >= maxExports {
		return errors.New("too many exports are waiting or running; try again shortly")
	}
	if d.byID[id] != nil {
		return errors.New("an export with this id was already started")
	}
	if d.byID == nil {
		d.byID = map[string]*exportDownload[T]{}
	}
	d.byID[id] = &exportDownload[T]{
		owner: owner, request: request, expires: now.Add(unclaimedExport), status: ExportStatus{State: ExportWaiting},
	}
	return nil
}

// Claim starts an export's one download. The caller closes the track.
func (d *ExportDownloads[T]) Claim(id, owner string) (request T, track *ExportTrack, ok bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	download := d.byID[id]
	if download == nil || download.owner != owner || download.status.State != ExportWaiting || time.Now().After(download.expires) {
		return request, nil, false
	}
	download.status.State = ExportRunning
	return download.request, &ExportTrack{update: func(change func(*ExportStatus)) {
		d.mu.Lock()
		defer d.mu.Unlock()
		change(&download.status)
		download.expires = time.Now().Add(finishedExport)
	}}, true
}

func (d *ExportDownloads[T]) Status(id, owner string) (ExportStatus, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	download := d.byID[id]
	if download == nil || download.owner != owner {
		return ExportStatus{}, false
	}
	return download.status, true
}

// ExportTrack reports one export's progress. A nil one reports nothing.
type ExportTrack struct {
	update  func(func(*ExportStatus))
	settled bool
}

func (t *ExportTrack) Progress(rows int) {
	if t != nil {
		t.update(func(status *ExportStatus) { status.Rows = rows })
	}
}

func (t *ExportTrack) Done(truncated bool) {
	if t != nil && !t.settled {
		t.settled = true
		t.update(func(status *ExportStatus) { status.State, status.Truncated = ExportDone, truncated })
	}
}

func (t *ExportTrack) Fail(reason string) {
	if t != nil && !t.settled {
		t.settled = true
		t.update(func(status *ExportStatus) { status.State, status.Error = ExportFailed, reason })
	}
}

// Close fails an export that reached no outcome, such as one whose handler
// panicked, which would otherwise be running for good.
func (t *ExportTrack) Close() { t.Fail("the export stopped unexpectedly") }

// ExportFailure is why an export failed, for the reader of its status.
func ExportFailure(r *http.Request, err error) string {
	if r.Context().Err() != nil {
		return "the download was cancelled"
	}
	return err.Error()
}

// SentWriter remembers what an export has sent. Once Started, the status line
// has gone, and dropping the connection is the only way left to tell a browser
// that its file is not whole.
type SentWriter struct {
	http.ResponseWriter
	Started bool

	status  int
	problem bytes.Buffer
}

func (w *SentWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *SentWriter) Write(p []byte) (int, error) {
	w.Started = true
	if w.status >= http.StatusBadRequest {
		w.problem.Write(p)
	}
	return w.ResponseWriter.Write(p)
}

func (w *SentWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// refusal is the reason of the error response that was sent, if one was.
func (w *SentWriter) refusal() (string, bool) {
	if w.status < http.StatusBadRequest {
		return "", false
	}
	var problem execError
	if err := json.Unmarshal(w.problem.Bytes(), &problem); err == nil && problem.Message != "" {
		return problem.Message, true
	}
	return http.StatusText(w.status), true
}
