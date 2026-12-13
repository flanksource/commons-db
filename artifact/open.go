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
	a, err := s.findRef(ctx, kind, ref)
	if err != nil {
		return nil, nil, err
	}
	return s.open(ctx, a)
}

func (s *Store) findRef(ctx context.Context, kind, ref string) (*Artifact, error) {
	return s.find(ctx, "kind = ? AND ref = ?", kind, ref)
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
	if err := s.touch(ctx, a); err != nil {
		return nil, nil, err
	}
	if a.BlobDeletedAt == nil {
		rc, err := s.read(ctx, a)
		if err == nil {
			return a, rc, nil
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
	return fresh, rc, nil
}

func (s *Store) touch(ctx context.Context, a *Artifact) error {
	now := s.now()
	if now.Sub(a.LastAccessedAt) < s.opts.TouchEvery {
		return nil
	}
	if err := s.db(ctx).Model(&Artifact{}).Where("id = ?", a.ID).
		UpdateColumn("last_accessed_at", now).Error; err != nil {
		return fmt.Errorf("artifact %s: touch: %w", a.ID, err)
	}
	a.LastAccessedAt = now
	return nil
}
