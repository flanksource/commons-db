package artifact

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
)

// rehydrate fetches a's content again from its upstream. Concurrent calls for
// one artifact share a single fetch.
func (s *Store) rehydrate(ctx context.Context, a *Artifact) (*Artifact, error) {
	fresh, err, _ := s.flight.Do(a.ID.String(), func() (any, error) {
		var current struct {
			Artifact
			Version string
		}
		result := s.db(ctx).Raw(`SELECT *, xmin::text AS version FROM artifacts WHERE id = ? AND tenant_id = ?`,
			a.ID, a.TenantID).Scan(&current)
		if result.Error != nil {
			return nil, fmt.Errorf("artifact %s: reload before rehydration: %w", a.ID, result.Error)
		}
		if result.RowsAffected == 0 {
			return nil, fmt.Errorf("%w: artifact %s", ErrNotFound, a.ID)
		}
		if current.BlobDeletedAt == nil {
			rc, err := s.read(ctx, &current.Artifact)
			if err == nil {
				return &current.Artifact, rc.Close()
			}
			if !errors.Is(err, ErrBlobNotFound) {
				return nil, fmt.Errorf("artifact %s: read current content: %w", a.ID, err)
			}
		}
		return s.refetch(ctx, current.Artifact, current.Version)
	})
	if err != nil {
		return nil, err
	}
	return fresh.(*Artifact), nil
}

func (s *Store) refetch(ctx context.Context, a Artifact, version string) (*Artifact, error) {
	rehydrator, ok := s.opts.Rehydrators[a.UpstreamKind]
	if a.UpstreamKind == "" || !ok {
		return nil, fmt.Errorf("%w: artifact %s (%s/%s) has no rehydrator for upstream kind %q",
			ErrGone, a.ID, a.Kind, a.Ref, a.UpstreamKind)
	}
	content, err := rehydrator.Fetch(s.opts.WithTenant(ctx, a.TenantID), a)
	if err != nil {
		return nil, fmt.Errorf("artifact %s: rehydrate from %s: %w", a.ID, a.UpstreamURL, err)
	}
	defer func() { _ = content.Body.Close() }()

	blobID, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("artifact: generate blob id: %w", err)
	}
	now := s.now()
	fresh := a
	if content.ContentType != "" {
		fresh.ContentType = content.ContentType
	}
	if content.ETag != "" {
		fresh.UpstreamETag = content.ETag
	}
	fresh.BlobDeletedAt, fresh.UpdatedAt, fresh.LastAccessedAt = nil, now, now
	if err := s.writeContent(ctx, &fresh, contentWrite{body: content.Body, key: blobKey(&fresh, blobID, now)}); err != nil {
		return nil, err
	}
	if err := s.saveRehydrated(ctx, &fresh, version); err != nil {
		if fresh.Path != "" {
			err = errors.Join(err, s.deleteUnownedBlob(context.WithoutCancel(ctx), fresh.Path))
		}
		return nil, err
	}
	return &fresh, nil
}

func (s *Store) saveRehydrated(ctx context.Context, a *Artifact, version string) error {
	result := s.db(ctx).Exec(`UPDATE artifacts SET path = NULLIF(?, ''), content = ?, size = ?, checksum = ?,
		content_type = NULLIF(?, ''), upstream_etag = NULLIF(?, ''), blob_deleted_at = NULL,
		compression = NULLIF(?, ''), updated_at = ?, last_accessed_at = GREATEST(last_accessed_at, ?)
		WHERE id = ? AND tenant_id = ? AND xmin::text = ?`,
		a.Path, a.Content, a.Size, a.Checksum, a.ContentType, a.UpstreamETag,
		a.Compression, a.UpdatedAt, a.LastAccessedAt, a.ID, a.TenantID, version)
	if result.Error != nil {
		return fmt.Errorf("artifact %s: save rehydrated content: %w", a.ID, result.Error)
	}
	if result.RowsAffected != 1 {
		return fmt.Errorf("artifact %s: changed or deleted during rehydration", a.ID)
	}
	return nil
}
