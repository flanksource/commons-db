// Package chunklog replicates record streams that several nodes append to into
// shared object storage, as immutable ndjson chunks a lease-holding compactor
// merges, sequences and ages through tiers.
//
// Each node writes its rows locally (an ndjson backend) and ships them as
// interim plain chunks (t0) named by the node and the local seqs they hold. The
// compactor folds t0 chunks into zstd chunks of the first tier, giving every
// row a global seq (gseq) that only grows, gaps allowed; later tiers merge
// those chunks into bigger ones and drop rows or fields as they age. Each
// commit creates the stream's next head, which names every chunk it is made
// of, only if absent: that is what keeps two compactors from ever committing
// the same gseq.
//
// Before compaction a row is identified by (node, local seq); a Cursor pairs
// the highest gseq a reader was given with the per-node local seqs it was given
// ahead of compaction, so a tail is delivered exactly once across compaction.
package chunklog

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

var (
	// ErrNotFound reports a key the store does not hold.
	ErrNotFound = errors.New("chunklog: object not found")

	// ErrConditionalUnsupported reports a store that cannot create an object
	// only when it is absent, so it cannot fence two compactors.
	ErrConditionalUnsupported = errors.New("chunklog: store cannot create an object only if it is absent")
)

// Store holds immutable objects under slash-separated keys.
type Store interface {
	// Put writes key atomically: a reader sees the whole object or none.
	Put(ctx context.Context, key string, body io.Reader) error
	// PutIfAbsent writes key only if it does not exist, reporting whether it
	// did. A store that cannot returns ErrConditionalUnsupported. When a reply
	// is lost, false or an error can follow a write that happened: Commit tells.
	PutIfAbsent(ctx context.Context, key string, body io.Reader) (bool, error)
	// Get returns ErrNotFound (wrapped or not) for a missing key.
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	// List returns every key under prefix, recursively, sorted.
	List(ctx context.Context, prefix string) ([]string, error)
	// Delete removes key; a missing key is not an error.
	Delete(ctx context.Context, key string) error
}

// Commit creates key only if absent, reporting whether key now holds data. A
// write whose reply was lost looks like a failure, or, sent again, like a
// rival's object, so key is read back first. False without an error means that
// another object holds key, and only then may the caller delete what data names.
func Commit(ctx context.Context, store Store, key string, data []byte) (bool, error) {
	created, err := store.PutIfAbsent(ctx, key, bytes.NewReader(data))
	if created || errors.Is(err, ErrConditionalUnsupported) {
		return created, err
	}
	stored, readErr := read(ctx, store, key)
	switch {
	case readErr == nil && bytes.Equal(stored, data):
		return true, nil
	case err != nil:
		return false, err
	case readErr != nil:
		return false, fmt.Errorf("chunklog: %s exists, but not whether this commit made it: %w", key, readErr)
	}
	return false, nil
}

// DirStore keeps objects as files under a directory, on a local or shared disk.
type DirStore struct{ root string }

// NewDirStore returns a store rooted at dir, creating it.
func NewDirStore(dir string) (*DirStore, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("chunklog: a store directory is required")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("chunklog: create store directory: %w", err)
	}
	return &DirStore{root: dir}, nil
}

func (s *DirStore) path(key string) (string, error) {
	if key == "" || strings.HasPrefix(key, "/") || slices.Contains(strings.Split(key, "/"), "..") {
		return "", fmt.Errorf("chunklog: invalid key %q", key)
	}
	return filepath.Join(s.root, filepath.FromSlash(key)), nil
}

// temp writes body beside path and returns the temporary file's name.
func (s *DirStore) temp(path string, body io.Reader) (string, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".put-*")
	if err != nil {
		return "", err
	}
	_, err = io.Copy(file, body)
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return "", errors.Join(err, os.Remove(file.Name()))
	}
	return file.Name(), nil
}

func (s *DirStore) Put(_ context.Context, key string, body io.Reader) error {
	path, err := s.path(key)
	if err != nil {
		return err
	}
	temp, err := s.temp(path, body)
	if err != nil {
		return fmt.Errorf("chunklog: put %s: %w", key, err)
	}
	if err := os.Rename(temp, path); err != nil {
		return errors.Join(fmt.Errorf("chunklog: put %s: %w", key, err), os.Remove(temp))
	}
	return nil
}

// PutIfAbsent links the written temporary file into place, which fails when
// the target exists, so of two racing writers exactly one creates it.
func (s *DirStore) PutIfAbsent(_ context.Context, key string, body io.Reader) (bool, error) {
	path, err := s.path(key)
	if err != nil {
		return false, err
	}
	temp, err := s.temp(path, body)
	if err != nil {
		return false, fmt.Errorf("chunklog: put %s: %w", key, err)
	}
	defer func() { _ = os.Remove(temp) }()
	if err := os.Link(temp, path); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return false, nil
		}
		if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.EXDEV) || errors.Is(err, syscall.ENOSYS) {
			return false, fmt.Errorf("chunklog: link %s: %w: %w", key, ErrConditionalUnsupported, err)
		}
		return false, fmt.Errorf("chunklog: put %s: %w", key, err)
	}
	return true, nil
}

func (s *DirStore) Get(_ context.Context, key string) (io.ReadCloser, error) {
	path, err := s.path(key)
	if err != nil {
		return nil, err
	}
	file, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, key)
	}
	return file, err
}

func (s *DirStore) List(_ context.Context, prefix string) ([]string, error) {
	var keys []string
	start := s.root
	if i := strings.LastIndexByte(prefix, '/'); i > 0 {
		dir, err := s.path(prefix[:i])
		if err != nil {
			return nil, err
		}
		start = dir
	}
	err := filepath.WalkDir(start, func(path string, entry fs.DirEntry, err error) error {
		if path == start && (errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)) {
			return filepath.SkipAll
		}
		if err != nil {
			return err
		}
		if entry.IsDir() || strings.HasPrefix(entry.Name(), ".put-") {
			return nil
		}
		rel, err := filepath.Rel(s.root, path)
		if err != nil {
			return err
		}
		if key := filepath.ToSlash(rel); strings.HasPrefix(key, prefix) {
			keys = append(keys, key)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("chunklog: list %s: %w", prefix, err)
	}
	slices.Sort(keys)
	return keys, nil
}

func (s *DirStore) Delete(_ context.Context, key string) error {
	path, err := s.path(key)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("chunklog: delete %s: %w", key, err)
	}
	return nil
}

// read is the whole object at key.
func read(ctx context.Context, store Store, key string) ([]byte, error) {
	body, err := store.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(body)
	return data, errors.Join(err, body.Close())
}
