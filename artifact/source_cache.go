package artifact

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/flanksource/clicky/cache/blob"
)

// SourceCacheOptions configures NewSourceCache.
type SourceCacheOptions struct {
	// Dir holds the local copies. It must be private to this process's user.
	Dir string
	// Provider is the shared copy, normally a CacheProvider, and partitions
	// local copies by tenant. Without one every caller shares them, so only a
	// single-tenant process may leave it nil.
	Provider blob.Provider
	// TTL is how long a local copy is served after it was filled; zero keeps
	// it until Prune. The provider applies its own.
	TTL time.Duration
	// MaxSize refuses larger content with ErrTooLarge, wherever it is read
	// from; zero is unlimited.
	MaxSize int64
}

// SourceCache reads content that lives elsewhere: from a local copy, then the
// shared one, then its source. Concurrent misses of a key load it once.
type SourceCache struct {
	blobs *blob.Cache
	opts  SourceCacheOptions
}

// Source is one piece of content. Key identifies it for good within the
// tenant: a canonical address, never a signed one that expires.
type Source struct {
	Key string
	// Load writes the content from its source.
	Load func(context.Context, io.Writer) error
	// Validate inspects loaded content before it is kept.
	Validate func(*os.File) error
}

func NewSourceCache(opts SourceCacheOptions) (*SourceCache, error) {
	if opts.TTL < 0 || opts.MaxSize < 0 {
		return nil, fmt.Errorf("source cache: TTL %s and maximum size %d cannot be negative", opts.TTL, opts.MaxSize)
	}
	blobs, err := blob.New(opts.Dir)
	if err != nil {
		return nil, fmt.Errorf("source cache: %w", err)
	}
	if opts.Provider != nil {
		blobs = blobs.WithProvider(opts.Provider)
	}
	return &SourceCache{blobs: blobs, opts: opts}, nil
}

// Open returns the content and whether a local copy served it. Close the file
// after use. A failed load is returned and nothing is kept, so the next Open
// tries the source again.
func (c *SourceCache) Open(ctx context.Context, source Source) (*os.File, bool, error) {
	if source.Key == "" || source.Load == nil {
		return nil, false, errors.New("source cache: a source needs a key and a loader")
	}
	open := blob.OpenOptions{
		Validate: func(file *os.File) error {
			if err := c.checkSize(file); err != nil || source.Validate == nil {
				return err
			}
			return source.Validate(file)
		},
		IsCorrupt: func(err error) bool { return errors.Is(err, ErrCorruptContent) },
		Load: func(ctx context.Context, file *os.File) error {
			return source.Load(ctx, &limitedWriter{writer: file, limit: c.opts.MaxSize})
		},
	}
	file, hit, err := c.blobs.Open(ctx, source.Key, open)
	if err != nil {
		return nil, false, err
	}
	if err := c.checkSize(file); err != nil {
		return nil, false, errors.Join(err, file.Close())
	}
	if !hit || c.opts.TTL == 0 {
		return file, hit, nil
	}
	info, err := file.Stat()
	if err != nil {
		return nil, false, errors.Join(err, file.Close())
	}
	if time.Since(info.ModTime()) < c.opts.TTL {
		return file, true, nil
	}
	// Only the expired copy is removed: another caller may have replaced it.
	if err := errors.Join(c.blobs.Delete(ctx, source.Key, file), file.Close()); err != nil {
		return nil, false, err
	}
	return c.blobs.Open(ctx, source.Key, open)
}

// checkSize covers copies kept by a cache with a larger limit.
func (c *SourceCache) checkSize(file *os.File) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if c.opts.MaxSize > 0 && info.Size() > c.opts.MaxSize {
		return fmt.Errorf("%w: more than %d bytes", ErrTooLarge, c.opts.MaxSize)
	}
	return nil
}

// Prune removes local copies filled before cutoff.
func (c *SourceCache) Prune(ctx context.Context, cutoff time.Time) error {
	return c.blobs.Prune(ctx, cutoff)
}

// limitedWriter fails a write that goes past limit; zero is unlimited.
type limitedWriter struct {
	writer         io.Writer
	limit, written int64
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	if w.limit > 0 && w.written+int64(len(p)) > w.limit {
		return 0, fmt.Errorf("%w: more than %d bytes", ErrTooLarge, w.limit)
	}
	n, err := w.writer.Write(p)
	w.written += int64(n)
	return n, err
}
