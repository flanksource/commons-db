package comments

import (
	_ "embed"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Schema describes version 1 JSON records. Attachment files hold raw bytes.
//
//go:embed records.schema.json
var Schema []byte

var ErrUnsupported = errors.New("comment host does not support this")

var (
	ErrNotFound  = errors.New("comment not found")
	ErrConflict  = errors.New("comment version or request conflict")
	ErrForbidden = errors.New("comment access denied")
)

type Principal struct {
	TenantID string
	Actor    Actor
}
type Target struct {
	URI      string          `json:"uri"`
	ScopeURI string          `json:"scopeUri"`
	Kind     string          `json:"kind"`
	Revision string          `json:"revision,omitempty"`
	Label    string          `json:"label,omitempty"`
	Selector json.RawMessage `json:"selector,omitempty"`
}
type Outcome struct {
	Kind     string    `json:"kind"`
	Summary  string    `json:"summary,omitempty"`
	Evidence []string  `json:"evidence,omitempty"`
	Actor    Actor     `json:"actor"`
	At       time.Time `json:"at"`
}
type Message struct {
	ID        string          `json:"id"`
	ParentID  string          `json:"parentId,omitempty"`
	Body      string          `json:"bodyMarkdown"`
	Author    Actor           `json:"author"`
	Content   json.RawMessage `json:"content,omitempty"`
	CreatedAt time.Time       `json:"createdAt"`
}
type Link struct {
	Relation string `json:"relation"`
	URI      string `json:"uri"`
}
type Comment struct {
	ID          string          `json:"id"`
	TenantID    string          `json:"tenantId"`
	Target      Target          `json:"target"`
	Body        string          `json:"bodyMarkdown"`
	Author      Actor           `json:"author"`
	WorkflowID  string          `json:"workflowId"`
	Status      string          `json:"status"`
	Phase       Phase           `json:"phase"`
	Assignee    *Actor          `json:"assignee,omitempty"`
	Resolution  *Outcome        `json:"resolution,omitempty"`
	Outcome     *Outcome        `json:"outcome,omitempty"`
	Content     json.RawMessage `json:"content,omitempty"`
	Links       []Link          `json:"links,omitempty"`
	Version     int64           `json:"version"`
	CreatedAt   time.Time       `json:"createdAt"`
	UpdatedAt   time.Time       `json:"updatedAt"`
	DeletedAt   *time.Time      `json:"deletedAt,omitempty"`
	Messages    []Message       `json:"messages,omitempty"`
	Attachments []Attachment    `json:"attachments,omitempty"`
}

type Event struct {
	Sequence  int64           `json:"sequence"`
	CommentID string          `json:"commentId"`
	Kind      string          `json:"kind"`
	Actor     Actor           `json:"actor"`
	At        time.Time       `json:"at"`
	Data      json.RawMessage `json:"data,omitempty"`
}
type Filter struct {
	ScopeURI  string `json:"scopeUri,omitempty" flag:"scope"`
	TargetURI string `json:"targetUri,omitempty" flag:"target"`
	// Phase, Status, Author and Kind each list the values a thread must have
	// one of; a value prefixed with "-" excludes threads that have it instead.
	Phase  []string `json:"phase,omitempty" flag:"phase" help:"Phases to list (active, awaiting_outcome, final); prefix one with - to exclude it"`
	Status []string `json:"status,omitempty" flag:"status" help:"Workflow statuses to list; prefix one with - to exclude it"`
	Author []string `json:"author,omitempty" flag:"author" help:"Author actor ids to list; prefix one with - to exclude it"`
	Kind   []string `json:"kind,omitempty" flag:"kind" help:"Target kinds to list (file, page, image); prefix one with - to exclude it"`
	Limit  int      `json:"limit" flag:"limit" default:"50"`
	Offset int      `json:"offset" flag:"offset"`
	// After pages by id instead of offset: only threads whose id sorts after
	// it, so a thread deleted or added mid-way neither skips nor repeats
	// another. Total then counts the threads after it. Exclusive with Offset.
	After  string `json:"after,omitempty" flag:"after" help:"List only threads whose id sorts after this one (keyset paging)"`
	Unread bool   `json:"unread,omitempty" flag:"unread"`
	// Path is a file or directory the host's Locate turns into a scope and target filter.
	Path string `json:"path,omitempty" flag:"path" help:"File or directory to list comments for (default: the current directory on the CLI)"`
	// TargetPrefix matches every target URI beneath a directory.
	TargetPrefix string `json:"targetPrefix,omitempty"`
}

type Change struct {
	Comment         Comment
	Message         *Message
	Attachment      *Attachment
	EditMessages    []Message
	DeleteMessageID string
	Event           Event
}

var ErrInvalid = errors.New("invalid comment input")

type Phase string

const (
	Active          Phase = "active"
	AwaitingOutcome Phase = "awaiting_outcome"
	Final           Phase = "final"
)

type Actor struct {
	Kind  string `json:"kind"`
	ID    string `json:"id"`
	Label string `json:"label,omitempty"`
}

type ReadMarker struct {
	CommentID string    `json:"commentId"`
	Version   int64     `json:"version"`
	At        time.Time `json:"at"`
}

type Page struct {
	Items  []Comment    `json:"items"`
	Total  int64        `json:"total"`
	Limit  int          `json:"limit"`
	Offset int          `json:"offset"`
	Read   []ReadMarker `json:"read"`
}

type Attachment struct {
	ID        string    `json:"id"`
	MessageID string    `json:"messageId,omitempty"`
	Name      string    `json:"name"`
	MediaType string    `json:"mediaType"`
	Size      int64     `json:"size"`
	SHA256    string    `json:"sha256"`
	Author    Actor     `json:"author"`
	CreatedAt time.Time `json:"createdAt"`
}

// SplitFacet splits a list filter's values into those it includes and those
// it excludes, which carry a "-" prefix.
func SplitFacet(values []string) (include, exclude []string) {
	for _, value := range values {
		if name, excluded := strings.CutPrefix(value, "-"); excluded {
			exclude = append(exclude, name)
		} else {
			include = append(include, value)
		}
	}
	return include, exclude
}
