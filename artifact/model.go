// Package artifact stores tenant-scoped files: small ones inline in Postgres,
// larger ones in a Backend, with expiry, tombstones and re-download from an
// upstream URL (rehydration).
package artifact

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/google/uuid"
)

var (
	// ErrNoStore is returned by Blobs when no store is attached to the context.
	ErrNoStore = errors.New("artifact: no store attached to context")
	// ErrNotFound means no artifact matches within the context tenant.
	ErrNotFound = errors.New("artifact: not found")
	// ErrGone means the artifact's blob was deleted and cannot be fetched again.
	ErrGone = errors.New("artifact: content is gone")
	// ErrTooLarge means a body exceeded SaveRequest.MaxSize.
	ErrTooLarge = errors.New("artifact: body exceeds the maximum size")
	// ErrBlobNotFound is what a Backend returns for a key it does not hold.
	ErrBlobNotFound = errors.New("artifact: blob not found")
	// ErrChanged means the artifact was saved again while its content was fetched from
	// its upstream; the newer content was kept, and opening it again serves it.
	ErrChanged = errors.New("artifact: changed while its content was fetched again")
	// ErrPathInUse means AdoptPath names a backend object another artifact already owns.
	ErrPathInUse = errors.New("artifact: path belongs to another artifact")
)

const compressionGzip = "gzip"

// Artifact is a row of the artifacts table. Nullable text columns read as "".
type Artifact struct {
	ID             uuid.UUID  `json:"id" gorm:"primaryKey"`
	TenantID       uuid.UUID  `json:"tenant_id"`
	Kind           string     `json:"kind"`
	Ref            string     `json:"ref"`
	OwnerKind      string     `json:"owner_kind,omitempty"`
	OwnerID        string     `json:"owner_id,omitempty"`
	CreatedBy      string     `json:"created_by,omitempty"`
	Filename       string     `json:"filename,omitempty"`
	ContentType    string     `json:"content_type,omitempty"`
	Size           int64      `json:"size"`
	Checksum       string     `json:"checksum"`
	Path           string     `json:"-"`
	Content        []byte     `json:"-"`
	Compression    string     `json:"compression,omitempty"`
	UpstreamKind   string     `json:"upstream_kind,omitempty"`
	UpstreamURL    string     `json:"upstream_url,omitempty"`
	UpstreamETag   string     `json:"upstream_etag,omitempty" gorm:"column:upstream_etag"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	LastAccessedAt time.Time  `json:"last_accessed_at"`
	ExpiresAt      *time.Time `json:"expires_at,omitempty"`
	BlobDeletedAt  *time.Time `json:"blob_deleted_at,omitempty"`
}

func (Artifact) TableName() string { return "artifacts" }

// Upstream records where an artifact's content can be downloaded again.
type Upstream struct {
	Kind string
	URL  string
	ETag string
}

// Content is what a Rehydrator fetched. The store closes Body.
type Content struct {
	Body        io.ReadCloser
	ContentType string
	ETag        string
}

// Rehydrator downloads an artifact's content again from its upstream. ctx
// carries the artifact's own tenant (Options.WithTenant), not the caller's.
type Rehydrator interface {
	Fetch(ctx context.Context, a Artifact) (Content, error)
}

// Filter narrows List; empty fields match everything and Limit 0 is unlimited.
type Filter struct {
	Kind      string
	OwnerKind string
	OwnerID   string
	Limit     int
}

// KindStats summarises one kind for the context tenant. Bytes counts only
// rows that still hold content.
type KindStats struct {
	Kind       string `json:"kind"`
	Count      int64  `json:"count"`
	Bytes      int64  `json:"bytes"`
	Tombstoned int64  `json:"tombstoned"`
	Expiring   int64  `json:"expiring"`
}
