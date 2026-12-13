package artifact

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"time"

	"github.com/google/uuid"
)

const sniffLen = 512

// meter hashes, counts and sniffs a body as it is read, and fails the read
// once more than max bytes (when max > 0) have passed through.
type meter struct {
	r     io.Reader
	hash  hash.Hash
	n     int64
	max   int64
	sniff []byte
}

func newMeter(r io.Reader, max int64) *meter {
	return &meter{r: r, hash: sha256.New(), max: max}
}

func (m *meter) Read(p []byte) (int, error) {
	n, err := m.r.Read(p)
	m.hash.Write(p[:n])
	m.n += int64(n)
	if len(m.sniff) < sniffLen {
		m.sniff = append(m.sniff, p[:min(n, sniffLen-len(m.sniff))]...)
	}
	if m.max > 0 && m.n > m.max {
		return n, fmt.Errorf("%w: more than %d bytes", ErrTooLarge, m.max)
	}
	return n, err
}

// describe records what the meter saw on a; a given content type is kept.
func (m *meter) describe(a *Artifact) {
	a.Size = m.n
	a.Checksum = hex.EncodeToString(m.hash.Sum(nil))
	if a.ContentType == "" {
		a.ContentType = http.DetectContentType(m.sniff)
	}
}

// blobKey is artifacts/<tenant>/<kind>/<yyyy>/<mm>/<blobID>. blobID is fresh
// per write, so a replacement never overwrites the blob it replaces.
// blobPrefix is the key space of the blobs the store writes; AdoptPath may not name one.
const blobPrefix = "artifacts/"

func blobKey(a *Artifact, blobID uuid.UUID, at time.Time) string {
	return fmt.Sprintf("%s%s/%s/%04d/%02d/%s", blobPrefix, a.TenantID, a.Kind, at.Year(), int(at.Month()), blobID)
}

type contentWrite struct {
	body         io.Reader
	maxSize      int64
	forceBackend bool
	// key is where the body goes when stored in the backend.
	key string
}

// writeContent stores the body inline when it fits InlineMax and backend
// storage was not requested. A backend write records its key in a.Path.
func (s *Store) writeContent(ctx context.Context, a *Artifact, w contentWrite) error {
	m := newMeter(w.body, w.maxSize)
	compress := a.Compression == compressionGzip
	var body io.Reader = m
	if !w.forceBackend {
		head, err := io.ReadAll(io.LimitReader(m, s.opts.InlineMax+1))
		if err != nil {
			return fmt.Errorf("artifact %s/%s: read body: %w", a.Kind, a.Ref, err)
		}
		if int64(len(head)) <= s.opts.InlineMax {
			if a.Content, err = encodeInline(head, compress); err != nil {
				return err
			}
			a.Path = ""
			m.describe(a)
			return nil
		}
		body = io.MultiReader(bytes.NewReader(head), m)
	}
	if err := s.writeBlob(ctx, w.key, body, compress); err != nil {
		cleanup := s.opts.Backend.Delete(ctx, w.key)
		return errors.Join(fmt.Errorf("artifact %s/%s: write blob %s: %w", a.Kind, a.Ref, w.key, err), cleanup)
	}
	a.Path, a.Content = w.key, nil
	m.describe(a)
	return nil
}

func encodeInline(body []byte, compress bool) ([]byte, error) {
	if !compress {
		return body, nil
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if _, err := gz.Write(body); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

var errBlobWriteDone = errors.New("artifact: blob write finished")

func (s *Store) writeBlob(ctx context.Context, key string, body io.Reader, compress bool) error {
	if !compress {
		return s.opts.Backend.Write(ctx, key, body)
	}
	pr, pw := io.Pipe()
	go func() {
		gz := gzip.NewWriter(pw)
		_, err := io.Copy(gz, body)
		if err == nil {
			err = gz.Close()
		}
		_ = pw.CloseWithError(err)
	}()
	err := s.opts.Backend.Write(ctx, key, pr)
	// Unblocks the gzip goroutine when the backend stopped reading early.
	_ = pr.CloseWithError(errBlobWriteDone)
	return err
}

// measure reads an object already in the backend to describe it, without
// copying it.
func (s *Store) measure(ctx context.Context, a *Artifact, maxSize int64) error {
	rc, err := s.read(ctx, a)
	if err != nil {
		return fmt.Errorf("artifact %s/%s: adopt %s: %w", a.Kind, a.Ref, a.Path, err)
	}
	defer func() { _ = rc.Close() }()
	m := newMeter(rc, maxSize)
	if _, err := io.Copy(io.Discard, m); err != nil {
		return fmt.Errorf("artifact %s/%s: adopt %s: %w", a.Kind, a.Ref, a.Path, err)
	}
	m.describe(a)
	return nil
}

// read opens a's stored bytes, decompressing them when needed.
func (s *Store) read(ctx context.Context, a *Artifact) (io.ReadCloser, error) {
	rc := io.NopCloser(bytes.NewReader(a.Content))
	if a.Path != "" {
		var err error
		if rc, err = s.opts.Backend.Read(ctx, a.Path); err != nil {
			return nil, err
		}
	}
	if a.Compression != compressionGzip {
		return rc, nil
	}
	gz, err := gzip.NewReader(rc)
	if err != nil {
		_ = rc.Close()
		return nil, fmt.Errorf("artifact %s: open gzip: %w", a.ID, err)
	}
	return gzipReadCloser{Reader: gz, underlying: rc}, nil
}

type gzipReadCloser struct {
	*gzip.Reader
	underlying io.Closer
}

func (g gzipReadCloser) Close() error {
	return errors.Join(g.Reader.Close(), g.underlying.Close())
}
