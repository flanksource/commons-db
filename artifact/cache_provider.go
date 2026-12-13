package artifact

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"regexp"
	"time"

	"github.com/google/uuid"
)

// CacheOptions configures a dedicated artifact kind used as a blob cache.
type CacheOptions struct {
	Kind string
	// ContentType overrides content sniffing when set.
	ContentType string
	// TTL is relative to each write. Zero disables fixed expiry.
	TTL time.Duration
}

// ErrCorruptContent indicates that cache metadata or content failed a size or
// SHA-256 integrity check.
var ErrCorruptContent = errors.New("artifact: corrupt cache content")

var cacheKindPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,254}$`)

// CacheProvider adapts an artifact store to a read-through, writeback cache.
// Each operation resolves its tenant from the supplied context.
type CacheProvider struct {
	store *Store
	opts  CacheOptions
}

// CacheProvider uses a dedicated, path-safe kind. Writes keep only metadata
// in PostgreSQL and stream uncompressed content to the backend.
func (s *Store) CacheProvider(opts CacheOptions) (*CacheProvider, error) {
	if !cacheKindPattern.MatchString(opts.Kind) {
		return nil, fmt.Errorf("artifact cache kind %q must be a single path segment of up to 255 letters, digits, dots, underscores or hyphens starting with a letter or digit", opts.Kind)
	}
	if opts.TTL < 0 {
		return nil, fmt.Errorf("artifact cache TTL cannot be negative, got %s", opts.TTL)
	}
	return &CacheProvider{store: s, opts: opts}, nil
}

// Namespace identifies the context tenant and kind for a caller's local cache.
func (p *CacheProvider) Namespace(ctx context.Context) (string, error) {
	tenant, err := p.store.tenant(ctx)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256([]byte(tenant.String() + "/" + p.opts.Kind))
	return fmt.Sprintf("artifact-%x", digest), nil
}

// Read returns a hit for a live reference. The caller closes the stream and
// must read it through EOF to verify its complete contents.
func (p *CacheProvider) Read(ctx context.Context, key string) (io.ReadCloser, bool, error) {
	a, err := p.store.findRef(ctx, p.opts.Kind, key)
	if errors.Is(err, ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if a.ExpiresAt != nil && !p.store.now().Before(*a.ExpiresAt) {
		return nil, false, nil
	}
	a, body, err := p.store.open(ctx, a)
	if errors.Is(err, ErrGone) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	checksum, err := hex.DecodeString(a.Checksum)
	if err != nil || len(checksum) != sha256.Size || a.Size < 0 {
		return nil, false, errors.Join(fmt.Errorf("%w: invalid size or checksum metadata for artifact %s", ErrCorruptContent, a.ID), body.Close())
	}
	return &cacheReadCloser{ReadCloser: body, id: a.ID, size: a.Size, checksum: checksum, hash: sha256.New()}, true, nil
}

// Write stores body under key in the operation's tenant, replacing the prior
// contents if that reference already exists.
func (p *CacheProvider) Write(ctx context.Context, key string, body io.Reader) error {
	req := SaveRequest{Kind: p.opts.Kind, Ref: key, ContentType: p.opts.ContentType, Body: body, ForceBackend: true}
	if p.opts.TTL > 0 {
		expires := p.store.now().Add(p.opts.TTL)
		req.ExpiresAt = &expires
	}
	_, err := p.store.Save(ctx, req)
	return err
}

type cacheReadCloser struct {
	io.ReadCloser
	id       uuid.UUID
	size     int64
	read     int64
	checksum []byte
	hash     hash.Hash
}

func (r *cacheReadCloser) Read(dst []byte) (int, error) {
	n, err := r.ReadCloser.Read(dst)
	if err != nil && err != io.EOF {
		return n, err
	}
	r.read += int64(n)
	_, _ = r.hash.Write(dst[:n])
	if r.read > r.size || (err == io.EOF && r.read != r.size) {
		return n, fmt.Errorf("%w: artifact %s size %d, expected %d", ErrCorruptContent, r.id, r.read, r.size)
	}
	if err == io.EOF && !bytes.Equal(r.hash.Sum(nil), r.checksum) {
		return n, fmt.Errorf("%w: artifact %s SHA-256 mismatch", ErrCorruptContent, r.id)
	}
	return n, err
}
