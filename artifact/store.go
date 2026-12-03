package artifact

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/singleflight"
	"gorm.io/gorm"
)

const (
	DefaultInlineMax  int64 = 64 << 10
	DefaultTouchEvery       = time.Hour
)

// TenantResolver returns the tenant of a call from its context. It must
// return an error when the context carries none.
type TenantResolver func(context.Context) (uuid.UUID, error)

type Options struct {
	DB      *gorm.DB
	Backend Backend
	Tenant  TenantResolver
	// WithTenant is Tenant's counterpart: it puts a tenant back on a context,
	// so rehydrators run under the artifact's tenant.
	WithTenant func(context.Context, uuid.UUID) context.Context
	// InlineMax is the largest body stored in the row; 0 means DefaultInlineMax.
	InlineMax   int64
	Rehydrators map[string]Rehydrator
	// Now defaults to time.Now.
	Now func() time.Time
	// TouchEvery throttles last_accessed_at updates; 0 means DefaultTouchEvery.
	TouchEvery time.Duration
}

type Store struct {
	opts   Options
	flight singleflight.Group
}

func New(opts Options) (*Store, error) {
	var missing []string
	if opts.DB == nil {
		missing = append(missing, "DB")
	}
	if opts.Backend == nil {
		missing = append(missing, "Backend")
	}
	if opts.Tenant == nil {
		missing = append(missing, "Tenant")
	}
	if opts.WithTenant == nil {
		missing = append(missing, "WithTenant")
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("artifact.New: missing required options %v", missing)
	}
	// Save reads InlineMax+1 bytes to tell inline content from a backend blob.
	if opts.InlineMax < 0 || opts.InlineMax == math.MaxInt64 {
		return nil, fmt.Errorf("artifact.New: InlineMax %d must be between 0 and math.MaxInt64-1", opts.InlineMax)
	}
	if opts.InlineMax == 0 {
		opts.InlineMax = DefaultInlineMax
	}
	if opts.TouchEvery == 0 {
		opts.TouchEvery = DefaultTouchEvery
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Store{opts: opts}, nil
}

// StoreKey is the context key a Store is attached under.
type StoreKey struct{}

func WithStore(ctx context.Context, s *Store) context.Context {
	return context.WithValue(ctx, StoreKey{}, s)
}

// Blobs returns the store attached to ctx, or ErrNoStore.
func Blobs(ctx context.Context) (*Store, error) {
	if s, ok := ctx.Value(StoreKey{}).(*Store); ok && s != nil {
		return s, nil
	}
	return nil, ErrNoStore
}

func (s *Store) now() time.Time { return s.opts.Now().UTC() }

func (s *Store) tenant(ctx context.Context) (uuid.UUID, error) {
	id, err := s.opts.Tenant(ctx)
	if err != nil {
		return uuid.Nil, fmt.Errorf("artifact: resolve tenant: %w", err)
	}
	if id == uuid.Nil {
		return uuid.Nil, errors.New("artifact: tenant resolver returned the nil UUID")
	}
	return id, nil
}

func (s *Store) db(ctx context.Context) *gorm.DB { return s.opts.DB.WithContext(ctx) }
