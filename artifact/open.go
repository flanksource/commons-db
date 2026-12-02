package artifact

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Open returns the artifact with id in the context tenant and its content.
// A deleted or missing blob is fetched again by the Rehydrator registered for
// the artifact's upstream kind; without one Open fails with ErrGone.
func (s *Store) Open(ctx context.Context, id uuid.UUID) (*Artifact, io.ReadCloser, error) {
	a, err := s.find(ctx, "id = ?", id)
	if err != nil {
		return nil, nil, err
	}
	return s.open(ctx, a)
}

// OpenRef is Open by the consumer's (kind, ref) handle.
func (s *Store) OpenRef(ctx context.Context, kind, ref string) (*Artifact, io.ReadCloser, error) {
	a, err := s.find(ctx, "kind = ? AND ref = ?", kind, ref)
	if err != nil {
		return nil, nil, err
	}
	return s.open(ctx, a)
}

// find loads one artifact of the context tenant.
func (s *Store) find(ctx context.Context, where string, args ...any) (*Artifact, error) {
	tenant, err := s.tenant(ctx)
	if err != nil {
		return nil, err
	}
	var a Artifact
	err = s.db(ctx).Where("tenant_id = ?", tenant).Where(where, args...).Take(&a).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, fmt.Errorf("%w: %s %v", ErrNotFound, where, args)
	}
	if err != nil {
		return nil, fmt.Errorf("artifact: find %s %v: %w", where, args, err)
	}
	return &a, nil
}

func (s *Store) open(ctx context.Context, a *Artifact) (*Artifact, io.ReadCloser, error) {
	if a.BlobDeletedAt == nil {
		rc, err := s.read(ctx, a)
		if err == nil {
			return s.touchOpen(ctx, a, rc)
		}
		if !errors.Is(err, ErrBlobNotFound) {
			return nil, nil, fmt.Errorf("artifact %s: read: %w", a.ID, err)
		}
	}
	fresh, err := s.rehydrate(ctx, a)
	if err != nil {
		return nil, nil, err
	}
	rc, err := s.read(ctx, fresh)
	if err != nil {
		return nil, nil, fmt.Errorf("artifact %s: read rehydrated content: %w", a.ID, err)
	}
	return s.touchOpen(ctx, fresh, rc)
}

func (s *Store) touchOpen(ctx context.Context, a *Artifact, rc io.ReadCloser) (*Artifact, io.ReadCloser, error) {
	var accessedAt = a.LastAccessedAt
	result := s.db(ctx).Raw(`UPDATE artifacts SET last_accessed_at = GREATEST(last_accessed_at, ?)
		WHERE id = ? AND tenant_id = ? AND blob_deleted_at IS NULL RETURNING last_accessed_at`,
		s.now(), a.ID, a.TenantID).Scan(&accessedAt)
	if result.Error != nil {
		return nil, nil, errors.Join(fmt.Errorf("artifact %s: touch: %w", a.ID, result.Error), rc.Close())
	}
	if result.RowsAffected != 1 {
		return nil, nil, errors.Join(fmt.Errorf("%w: artifact %s disappeared during open", ErrGone, a.ID), rc.Close())
	}
	opened := *a
	opened.LastAccessedAt = accessedAt
	return &opened, rc, nil
}
