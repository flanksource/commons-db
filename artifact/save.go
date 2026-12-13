package artifact

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
)

// SaveRequest describes one artifact. Saving the same (Kind, Ref) again
// replaces every field and the content, keeping the artifact's ID.
type SaveRequest struct {
	Kind        string
	Ref         string
	Filename    string
	ContentType string
	OwnerKind   string
	OwnerID     string
	CreatedBy   string
	// Compress stores the content gzipped. With AdoptPath it declares that the
	// adopted object already is gzip.
	Compress  bool
	ExpiresAt *time.Time
	Upstream  *Upstream
	Body      io.Reader
	// AdoptPath registers an object already stored in the Backend at this key,
	// in place and without copying it. Body must be nil. The key must be canonical
	// and outside the store's own artifacts/ key space. One artifact owns each
	// object: adopting one another artifact owns fails with ErrPathInUse.
	AdoptPath string
	// MaxSize rejects bodies larger than this many bytes with ErrTooLarge; 0 is
	// unlimited.
	MaxSize int64
	// ForceBackend stores the body as a backend blob regardless of its size.
	ForceBackend bool
}

func (r SaveRequest) validate() error {
	switch {
	case r.Kind == "" || r.Ref == "":
		return fmt.Errorf("artifact: Kind and Ref are required (kind %q, ref %q)", r.Kind, r.Ref)
	case (r.Body == nil) == (r.AdoptPath == ""):
		return fmt.Errorf("artifact %s/%s: exactly one of Body and AdoptPath is required", r.Kind, r.Ref)
	case r.AdoptPath != "":
		return validateAdoptPath(r.AdoptPath)
	}
	return nil
}

// validateAdoptPath accepts only a canonical relative key outside the store's own blobs, so
// the unique path index sees every alias of an object as the same key, and no adoption can
// claim a blob the store wrote (and may be about to delete).
func validateAdoptPath(key string) error {
	switch {
	case key != path.Clean(key) || strings.HasPrefix(key, "/") || key == ".." || strings.HasPrefix(key, "../"):
		return fmt.Errorf("artifact: AdoptPath %q is not a canonical relative key", key)
	case strings.HasPrefix(key, blobPrefix):
		return fmt.Errorf("artifact: AdoptPath %q is in the store's own %s key space", key, blobPrefix)
	}
	return nil
}

// Save stores a body (or adopts an existing backend object) and upserts its
// row. A blob the upsert replaced is deleted after the commit; if that fails
// the saved artifact is returned together with the error.
func (s *Store) Save(ctx context.Context, req SaveRequest) (*Artifact, error) {
	if err := req.validate(); err != nil {
		return nil, err
	}
	a, err := s.newArtifact(ctx, req)
	if err != nil {
		return nil, err
	}
	if req.AdoptPath != "" {
		err = s.measure(ctx, a, req.MaxSize)
	} else {
		err = s.writeContent(ctx, a, contentWrite{
			body: req.Body, maxSize: req.MaxSize, key: blobKey(a, a.ID, a.CreatedAt), forceBackend: req.ForceBackend,
		})
	}
	if err != nil {
		return nil, err
	}
	return s.upsert(ctx, a, req.AdoptPath == "")
}

func (s *Store) newArtifact(ctx context.Context, req SaveRequest) (*Artifact, error) {
	tenant, err := s.tenant(ctx)
	if err != nil {
		return nil, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("artifact: generate id: %w", err)
	}
	now := s.now()
	a := &Artifact{
		ID: id, TenantID: tenant, Kind: req.Kind, Ref: req.Ref,
		OwnerKind: req.OwnerKind, OwnerID: req.OwnerID, CreatedBy: req.CreatedBy,
		Filename: req.Filename, ContentType: req.ContentType, Path: req.AdoptPath,
		ExpiresAt: req.ExpiresAt, CreatedAt: now, UpdatedAt: now, LastAccessedAt: now,
	}
	if req.Compress {
		a.Compression = compressionGzip
	}
	if req.Upstream != nil {
		a.UpstreamKind, a.UpstreamURL, a.UpstreamETag = req.Upstream.Kind, req.Upstream.URL, req.Upstream.ETag
	}
	return a, nil
}

const upsertSQL = `INSERT INTO artifacts (id, tenant_id, kind, ref, owner_kind, owner_id, created_by,
	filename, content_type, size, checksum, path, content, compression,
	upstream_kind, upstream_url, upstream_etag, created_at, updated_at, last_accessed_at, expires_at)
VALUES (@id, @tenant_id, @kind, @ref, NULLIF(@owner_kind, ''), NULLIF(@owner_id, ''), NULLIF(@created_by, ''),
	NULLIF(@filename, ''), NULLIF(@content_type, ''), @size, @checksum, NULLIF(@path, ''), @content, NULLIF(@compression, ''),
	NULLIF(@upstream_kind, ''), NULLIF(@upstream_url, ''), NULLIF(@upstream_etag, ''), @now, @now, @now, @expires_at)
ON CONFLICT (tenant_id, kind, ref) DO UPDATE SET
	owner_kind = EXCLUDED.owner_kind, owner_id = EXCLUDED.owner_id, created_by = EXCLUDED.created_by,
	filename = EXCLUDED.filename, content_type = EXCLUDED.content_type, size = EXCLUDED.size,
	checksum = EXCLUDED.checksum, path = EXCLUDED.path, content = EXCLUDED.content,
	compression = EXCLUDED.compression, upstream_kind = EXCLUDED.upstream_kind,
	upstream_url = EXCLUDED.upstream_url, upstream_etag = EXCLUDED.upstream_etag,
	updated_at = EXCLUDED.updated_at, last_accessed_at = EXCLUDED.last_accessed_at,
	expires_at = EXCLUDED.expires_at, blob_deleted_at = NULL
RETURNING *`

// upsert writes a's row. ownsBlob says a.Path was written by this save, so it
// is removed again when the row cannot be written.
func (s *Store) upsert(ctx context.Context, a *Artifact, ownsBlob bool) (*Artifact, error) {
	var replaced *string
	var saved Artifact
	err := s.db(ctx).Transaction(func(tx *gorm.DB) error {
		// FOR UPDATE cannot lock a row that does not exist yet, so two first saves of one ref
		// would each miss the other's blob; the lock makes the second read the first's row.
		if err := advisoryLock(tx, "ref:"+a.TenantID.String()+"/"+a.Kind+"/"+a.Ref); err != nil {
			return err
		}
		if !ownsBlob {
			if err := s.reserveAdopted(ctx, tx, a.Path); err != nil {
				return err
			}
		}
		if err := tx.Raw(`SELECT path FROM artifacts WHERE tenant_id = ? AND kind = ? AND ref = ? FOR UPDATE`,
			a.TenantID, a.Kind, a.Ref).Scan(&replaced).Error; err != nil {
			return err
		}
		return tx.Raw(upsertSQL, upsertArgs(a)).Scan(&saved).Error
	})
	if isPathTaken(err) {
		err = fmt.Errorf("%w: %s", ErrPathInUse, a.Path)
	}
	if err != nil {
		err = fmt.Errorf("artifact %s/%s: save row: %w", a.Kind, a.Ref, err)
		if ownsBlob && a.Path != "" {
			err = errors.Join(err, s.opts.Backend.Delete(ctx, a.Path))
		}
		return nil, err
	}
	if replaced != nil && *replaced != "" && *replaced != saved.Path {
		if err := s.deleteBlob(ctx, *replaced); err != nil {
			return &saved, fmt.Errorf("artifact %s: saved, but deleting replaced blob %s failed: %w", saved.ID, *replaced, err)
		}
	}
	return &saved, nil
}

func advisoryLock(tx *gorm.DB, key string) error {
	if err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended(?, 0))`, key).Error; err != nil {
		return fmt.Errorf("lock %s: %w", key, err)
	}
	return nil
}

// reserveAdopted takes key's path lock for the adopting transaction and checks that the
// object is still there: deleteBlob holds the same lock, so an object that a delete had
// already started on is gone by now, and one it has not started on is kept for this row.
func (s *Store) reserveAdopted(ctx context.Context, tx *gorm.DB, key string) error {
	if err := advisoryLock(tx, "path:"+key); err != nil {
		return err
	}
	rc, err := s.opts.Backend.Read(ctx, key)
	if err != nil {
		return fmt.Errorf("adopt %s: %w", key, err)
	}
	return rc.Close()
}

// deleteBlob removes a backend object no artifact references any more, under its path lock,
// so no adoption can register the object while it is deleted.
func (s *Store) deleteBlob(ctx context.Context, key string) error {
	return s.db(ctx).Transaction(func(tx *gorm.DB) error {
		if err := advisoryLock(tx, "path:"+key); err != nil {
			return err
		}
		var referenced bool
		if err := tx.Raw(`SELECT EXISTS (SELECT 1 FROM artifacts WHERE path = ?)`, key).Scan(&referenced).Error; err != nil {
			return fmt.Errorf("check references to %s: %w", key, err)
		}
		if referenced {
			return nil
		}
		return s.opts.Backend.Delete(ctx, key)
	})
}

func isPathTaken(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == pgerrcode.UniqueViolation && pgErr.ConstraintName == "artifacts_path_key"
}

func upsertArgs(a *Artifact) map[string]any {
	return map[string]any{
		"id": a.ID, "tenant_id": a.TenantID, "kind": a.Kind, "ref": a.Ref,
		"owner_kind": a.OwnerKind, "owner_id": a.OwnerID, "created_by": a.CreatedBy,
		"filename": a.Filename, "content_type": a.ContentType, "size": a.Size, "checksum": a.Checksum,
		"path": a.Path, "content": a.Content, "compression": a.Compression,
		"upstream_kind": a.UpstreamKind, "upstream_url": a.UpstreamURL, "upstream_etag": a.UpstreamETag,
		"now": a.CreatedAt, "expires_at": a.ExpiresAt,
	}
}
