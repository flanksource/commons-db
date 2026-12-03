package artifact_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/flanksource/commons-db/artifact"
	artifactschema "github.com/flanksource/commons-db/artifact/schema"
	"github.com/flanksource/commons-db/dbtest"
	"github.com/flanksource/commons-db/fs"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gorm.io/gorm"
)

type tenantKey struct{}
type rehydrateScopeKey struct{}

var errNoTenant = errors.New("test: no tenant on context")

func withTenant(ctx context.Context, id uuid.UUID) context.Context {
	return context.WithValue(ctx, tenantKey{}, id)
}

func tenantOf(ctx context.Context) (uuid.UUID, error) {
	id, ok := ctx.Value(tenantKey{}).(uuid.UUID)
	if !ok {
		return uuid.Nil, errNoTenant
	}
	return id, nil
}

// scopeTenant marks contexts the store built for a rehydrator, so a spec can
// tell the artifact's tenant apart from the caller's.
func scopeTenant(ctx context.Context, id uuid.UUID) context.Context {
	return context.WithValue(withTenant(ctx, id), rehydrateScopeKey{}, id)
}

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type harness struct {
	db    *gorm.DB
	dir   string
	clock *clock
	store *artifact.Store
}

// newHarness opens an isolated, migrated database and a store over a local
// directory backend. Call it from BeforeAll of an Ordered container.
func newHarness(name string, configure func(*artifact.Options)) *harness {
	GinkgoHelper()
	handle := dbtest.ForGinkgo(dbtest.Options{Name: name})
	Expect(artifactschema.Migrate(context.Background(), handle.DSN())).To(Succeed())

	h := &harness{
		db:    handle.Gorm(),
		dir:   GinkgoT().TempDir(),
		clock: &clock{now: time.Date(2026, 3, 14, 9, 0, 0, 0, time.UTC)},
	}
	opts := artifact.Options{
		DB:         h.db,
		Backend:    artifact.FromFilesystem(fs.NewLocalFS(h.dir)),
		Tenant:     tenantOf,
		WithTenant: scopeTenant,
		InlineMax:  16,
		Now:        h.clock.Now,
	}
	if configure != nil {
		configure(&opts)
	}
	store, err := artifact.New(opts)
	Expect(err).NotTo(HaveOccurred())
	h.store = store
	return h
}

// hookedBackend lets a spec fail or hold a Delete of the backend it wraps.
type hookedBackend struct {
	artifact.Backend
	mu       sync.Mutex
	onDelete func(key string) error
}

func (b *hookedBackend) setOnDelete(hook func(key string) error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.onDelete = hook
}

func (b *hookedBackend) Delete(ctx context.Context, key string) error {
	b.mu.Lock()
	hook := b.onDelete
	b.mu.Unlock()
	if hook != nil {
		if err := hook(key); err != nil {
			return err
		}
	}
	return b.Backend.Delete(ctx, key)
}

func sha(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func gzipped(b []byte) []byte {
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	_, err := w.Write(b)
	Expect(err).NotTo(HaveOccurred())
	Expect(w.Close()).To(Succeed())
	return buf.Bytes()
}

func readAll(a *artifact.Artifact, rc io.ReadCloser, err error) []byte {
	GinkgoHelper()
	Expect(err).NotTo(HaveOccurred())
	Expect(a).NotTo(BeNil())
	defer func() { Expect(rc.Close()).To(Succeed()) }()
	body, err := io.ReadAll(rc)
	Expect(err).NotTo(HaveOccurred())
	return body
}

// row reads the stored columns the API does not expose directly.
type row struct {
	Path          *string
	Content       []byte
	Compression   *string
	BlobDeletedAt *time.Time
	ExpiresAt     *time.Time
	OwnerKind     *string
	OwnerID       *string
}

func (h *harness) row(id uuid.UUID) (row, error) {
	var r row
	res := h.db.Raw(`SELECT path, content, compression, blob_deleted_at, expires_at, owner_kind, owner_id
		FROM artifacts WHERE id = ?`, id).Scan(&r)
	if res.Error != nil {
		return r, res.Error
	}
	if res.RowsAffected == 0 {
		return r, artifact.ErrNotFound
	}
	return r, nil
}
