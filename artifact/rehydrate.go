package artifact

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
)

// rehydrate fetches a's content again from its upstream. Concurrent calls for
// one artifact share a single fetch, and a call arriving after it finished is
// served what it restored.
func (s *Store) rehydrate(ctx context.Context, a *Artifact) (*Artifact, error) {
	fresh, err, _ := s.flight.Do(a.ID.String(), func() (any, error) {
		current, err := s.find(ctx, "id = ?", a.ID)
		if err != nil {
			return nil, err
		}
		// Saved or restored since the caller read it: its content is in place.
		if current.BlobDeletedAt == nil && !sameContent(*current, *a) {
			return current, nil
		}
		// The row as it is now names the upstream, not the caller's older read of it.
		rehydrator, ok := s.opts.Rehydrators[current.UpstreamKind]
		if current.UpstreamKind == "" || !ok {
			return nil, fmt.Errorf("%w: artifact %s (%s/%s) has no rehydrator for upstream kind %q",
				ErrGone, current.ID, current.Kind, current.Ref, current.UpstreamKind)
		}
		return s.refetch(ctx, rehydrator, *current)
	})
	if err != nil {
		return nil, err
	}
	return fresh.(*Artifact), nil
}

func (s *Store) refetch(ctx context.Context, rehydrator Rehydrator, a Artifact) (*Artifact, error) {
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
	if err := s.saveRehydrated(ctx, &fresh, a); err != nil {
		if fresh.Path != "" {
			err = errors.Join(err, s.opts.Backend.Delete(ctx, fresh.Path))
		}
		return nil, err
	}
	return &fresh, nil
}

// sameContent reports whether a and b hold the same stored content. A save of a body stores
// a new blob key (UUIDv7) or inline content without one and clears the tombstone, and Expire
// sets it. Adopting the same key again may change only the compression it is read with.
// Claim and Release change none of the three.
func sameContent(a, b Artifact) bool {
	sameTomb := (a.BlobDeletedAt == nil) == (b.BlobDeletedAt == nil) &&
		(a.BlobDeletedAt == nil || a.BlobDeletedAt.Equal(*b.BlobDeletedAt))
	return a.Path == b.Path && a.Compression == b.Compression && sameTomb
}

// saveRehydrated writes a's refetched content, but only over the content refetch started
// from (was): a row deleted or saved again since then answers ErrNotFound or ErrChanged.
func (s *Store) saveRehydrated(ctx context.Context, a *Artifact, was Artifact) error {
	res := s.db(ctx).Exec(`UPDATE artifacts SET path = NULLIF(?, ''), content = ?, size = ?, checksum = ?,
		content_type = NULLIF(?, ''), upstream_etag = NULLIF(?, ''), blob_deleted_at = NULL,
		updated_at = ?, last_accessed_at = ?
		WHERE id = ? AND path IS NOT DISTINCT FROM NULLIF(?, '') AND blob_deleted_at IS NOT DISTINCT FROM ?
		AND compression IS NOT DISTINCT FROM NULLIF(?, '')`,
		a.Path, a.Content, a.Size, a.Checksum, a.ContentType, a.UpstreamETag,
		a.UpdatedAt, a.LastAccessedAt, a.ID, was.Path, was.BlobDeletedAt, was.Compression)
	if res.Error != nil {
		return fmt.Errorf("artifact %s: save rehydrated content: %w", a.ID, res.Error)
	}
	if res.RowsAffected > 0 {
		return nil
	}
	if _, err := s.find(ctx, "id = ?", a.ID); err != nil {
		return err
	}
	return fmt.Errorf("%w: artifact %s", ErrChanged, a.ID)
}
