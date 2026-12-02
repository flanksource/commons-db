package artifact

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Claim gives the artifacts an owner and stops them expiring. Every ref must
// exist in the context tenant, or nothing changes and ErrNotFound is returned.
func (s *Store) Claim(ctx context.Context, kind string, refs []string, ownerKind, ownerID string) error {
	return s.updateRefs(ctx, kind, refs, map[string]any{
		"expires_at": nil, "owner_kind": nullable(ownerKind), "owner_id": nullable(ownerID),
	})
}

// Release makes the artifacts expire at the given time, with the same
// all-or-nothing rule as Claim.
func (s *Store) Release(ctx context.Context, kind string, refs []string, at time.Time) error {
	return s.updateRefs(ctx, kind, refs, map[string]any{"expires_at": at})
}

func (s *Store) updateRefs(ctx context.Context, kind string, refs []string, set map[string]any) error {
	tenant, err := s.tenant(ctx)
	if err != nil || len(refs) == 0 {
		return err
	}
	unique := slices.Compact(slices.Sorted(slices.Values(refs)))
	set["updated_at"] = s.now()
	return s.db(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&Artifact{}).Where("tenant_id = ? AND kind = ? AND ref IN ?", tenant, kind, unique).Updates(set)
		if res.Error != nil {
			return fmt.Errorf("artifact: update %s refs %v: %w", kind, unique, res.Error)
		}
		if res.RowsAffected != int64(len(unique)) {
			return fmt.Errorf("%w: only %d of %s refs %v exist", ErrNotFound, res.RowsAffected, kind, unique)
		}
		return nil
	})
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// Delete removes the artifact's blob, then its row.
func (s *Store) Delete(ctx context.Context, id uuid.UUID) error {
	tenant, err := s.tenant(ctx)
	if err != nil {
		return err
	}
	return s.db(ctx).Transaction(func(tx *gorm.DB) error {
		var a Artifact
		err := tx.Select("id", "path").Where("id = ? AND tenant_id = ?", id, tenant).
			Clauses(clause.Locking{Strength: "UPDATE"}).Take(&a).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("%w: artifact %s", ErrNotFound, id)
		}
		if err != nil {
			return fmt.Errorf("artifact %s: lock for delete: %w", id, err)
		}
		if a.Path != "" {
			if err := s.opts.Backend.Delete(ctx, a.Path); err != nil {
				return fmt.Errorf("artifact %s: delete blob %s: %w", id, a.Path, err)
			}
		}
		if err := tx.Delete(&a).Error; err != nil {
			return fmt.Errorf("artifact %s: delete row: %w", id, err)
		}
		return nil
	})
}

// List returns the context tenant's artifacts, newest first, without their
// inline content.
func (s *Store) List(ctx context.Context, f Filter) ([]Artifact, error) {
	tenant, err := s.tenant(ctx)
	if err != nil {
		return nil, err
	}
	q := s.db(ctx).Omit("content").Where("tenant_id = ?", tenant)
	for column, value := range map[string]string{"kind": f.Kind, "owner_kind": f.OwnerKind, "owner_id": f.OwnerID} {
		if value != "" {
			q = q.Where(column+" = ?", value)
		}
	}
	if f.Limit > 0 {
		q = q.Limit(f.Limit)
	}
	var out []Artifact
	if err := q.Order("created_at DESC, id DESC").Find(&out).Error; err != nil {
		return nil, fmt.Errorf("artifact: list %+v: %w", f, err)
	}
	return out, nil
}

// Stats summarises the context tenant's artifacts per kind.
func (s *Store) Stats(ctx context.Context) ([]KindStats, error) {
	tenant, err := s.tenant(ctx)
	if err != nil {
		return nil, err
	}
	var out []KindStats
	err = s.db(ctx).Raw(`SELECT kind, count(*) AS count,
			COALESCE(sum(size) FILTER (WHERE blob_deleted_at IS NULL), 0) AS bytes,
			count(*) FILTER (WHERE blob_deleted_at IS NOT NULL) AS tombstoned,
			count(*) FILTER (WHERE expires_at IS NOT NULL) AS expiring
		FROM artifacts WHERE tenant_id = ? GROUP BY kind ORDER BY kind`, tenant).Scan(&out).Error
	if err != nil {
		return nil, fmt.Errorf("artifact: stats: %w", err)
	}
	return out, nil
}
