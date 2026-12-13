package artifact

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const DefaultExpireBatch = 500

// Policy expires a kind's artifacts that nobody opened for IdleWindow. It applies only to
// artifacts without an owner: one that Claim (or a Save naming an owner) gave an owner is
// held by it, and expires only at its expires_at.
type Policy struct {
	IdleWindow time.Duration
}

type ExpireOptions struct {
	// Now defaults to the store's clock.
	Now      time.Time
	Policies map[string]Policy
	// Kind limits expiration to one artifact kind. Empty includes every kind.
	Kind string
	// Batch is the rows locked per transaction; 0 means DefaultExpireBatch.
	Batch  int
	DryRun bool
}

// ExpireReport counts what Expire removed (or, with DryRun, would remove).
// Bytes is the uncompressed size of the removed content.
type ExpireReport struct {
	Tombstoned int
	Deleted    int
	Bytes      int64
}

// Expire removes content across tenants after its fixed expiry or idle
// deadline. Kind optionally narrows the candidates. Rows with an upstream
// URL become rehydratable tombstones. Expire deletes other rows and removes
// their blobs after the transaction commits.
func (s *Store) Expire(ctx context.Context, opts ExpireOptions) (ExpireReport, error) {
	if opts.Now.IsZero() {
		opts.Now = s.now()
	}
	if opts.Batch == 0 {
		opts.Batch = DefaultExpireBatch
	}
	where, args, err := expiryCandidates(opts)
	if err != nil {
		return ExpireReport{}, err
	}
	if opts.DryRun {
		return s.countExpiring(ctx, where, args)
	}
	var total ExpireReport
	for {
		batch, rows, err := s.expireBatch(ctx, opts, where, args)
		total.Tombstoned += batch.Tombstoned
		total.Deleted += batch.Deleted
		total.Bytes += batch.Bytes
		if err != nil || rows < opts.Batch {
			return total, err
		}
	}
}

func expiryCandidates(opts ExpireOptions) (string, []any, error) {
	if opts.Batch < 0 {
		return "", nil, fmt.Errorf("artifact: expire batch must be positive, got %d", opts.Batch)
	}
	clauses, args := []string{"expires_at < ?"}, []any{opts.Now}
	for kind, policy := range opts.Policies {
		if policy.IdleWindow <= 0 {
			return "", nil, fmt.Errorf("artifact: expire policy for %q needs a positive IdleWindow, got %s", kind, policy.IdleWindow)
		}
		clauses = append(clauses, "(kind = ? AND owner_kind IS NULL AND last_accessed_at < ?)")
		args = append(args, kind, opts.Now.Add(-policy.IdleWindow))
	}
	where := "blob_deleted_at IS NULL AND (" + strings.Join(clauses, " OR ") + ")"
	if opts.Kind != "" {
		where += " AND kind = ?"
		args = append(args, opts.Kind)
	}
	return where, args, nil
}

func (s *Store) countExpiring(ctx context.Context, where string, args []any) (ExpireReport, error) {
	var report ExpireReport
	err := s.db(ctx).Model(&Artifact{}).Where(where, args...).Select(`
		count(*) FILTER (WHERE upstream_url IS NOT NULL) AS tombstoned,
		count(*) FILTER (WHERE upstream_url IS NULL) AS deleted,
		COALESCE(sum(size), 0) AS bytes`).Scan(&report).Error
	if err != nil {
		return ExpireReport{}, fmt.Errorf("artifact: count expiring: %w", err)
	}
	return report, nil
}

// expireBatch locks up to opts.Batch candidates and expires them, returning
// how many rows it locked. A blob that cannot be deleted is left behind and
// reported; its row is expired all the same.
func (s *Store) expireBatch(ctx context.Context, opts ExpireOptions, where string, args []any) (ExpireReport, int, error) {
	var report ExpireReport
	var rows []Artifact
	err := s.db(ctx).Transaction(func(tx *gorm.DB) error {
		err := tx.Omit("content").Where(where, args...).Order("id").Limit(opts.Batch).
			Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).Find(&rows).Error
		if err != nil {
			return fmt.Errorf("artifact: select expiring: %w", err)
		}
		var tombstone, remove []uuid.UUID
		for _, a := range rows {
			report.Bytes += a.Size
			if a.UpstreamURL != "" {
				tombstone = append(tombstone, a.ID)
			} else {
				remove = append(remove, a.ID)
			}
		}
		report.Tombstoned, report.Deleted = len(tombstone), len(remove)
		return applyExpiry(tx, tombstone, remove, opts.Now)
	})
	if err != nil {
		return ExpireReport{}, 0, err
	}
	var errs []error
	for _, a := range rows {
		if a.Path == "" {
			continue
		}
		if err := s.deleteBlob(ctx, a.Path); err != nil {
			errs = append(errs, fmt.Errorf("artifact %s: expired, but deleting blob %s failed: %w", a.ID, a.Path, err))
		}
	}
	return report, len(rows), errors.Join(errs...)
}

func applyExpiry(tx *gorm.DB, tombstone, remove []uuid.UUID, now time.Time) error {
	if len(tombstone) > 0 {
		err := tx.Model(&Artifact{}).Where("id IN ?", tombstone).Updates(map[string]any{
			"path": nil, "content": nil, "blob_deleted_at": now, "updated_at": now,
		}).Error
		if err != nil {
			return fmt.Errorf("artifact: tombstone %d rows: %w", len(tombstone), err)
		}
	}
	if len(remove) > 0 {
		if err := tx.Where("id IN ?", remove).Delete(&Artifact{}).Error; err != nil {
			return fmt.Errorf("artifact: delete %d rows: %w", len(remove), err)
		}
	}
	return nil
}
