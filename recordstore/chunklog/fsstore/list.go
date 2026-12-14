package fsstore

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	iofs "io/fs"
	"path"
	"slices"
	"strings"
)

// prefixDir is the deepest directory every key under prefix lies in.
func prefixDir(prefix string) (string, error) {
	if strings.HasPrefix(prefix, "/") || slices.Contains(strings.Split(prefix, "/"), "..") {
		return "", fmt.Errorf("invalid prefix %q", prefix)
	}
	if index := strings.LastIndex(prefix, "/"); index >= 0 {
		return prefix[:index], nil
	}
	return "", nil
}

// walk lists a hierarchical filesystem, one ReadDir per directory, from the
// prefix's directory down. ReadDir names entries by their base name.
func (s *Store) walk(ctx context.Context, prefix string) ([]string, error) {
	root, err := prefixDir(prefix)
	if err != nil {
		return nil, err
	}
	var keys []string
	var visit func(dir string) error
	visit = func(dir string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries, err := s.filesystem.ReadDir(cmp.Or(dir, "."))
		if errors.Is(err, iofs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, entry := range entries {
			key := path.Join(dir, entry.Name())
			switch {
			case !strings.HasPrefix(key, prefix):
			case entry.IsDir():
				if err := visit(key); err != nil {
					return err
				}
			default:
				keys = append(keys, key)
			}
		}
		return nil
	}
	return keys, visit(root)
}

// listS3 lists a flat S3 key space. The S3 filesystem's ReadDir takes a
// doublestar pattern, listing by the pattern's literal directory and matching
// each key, so the prefix's directory is listed with "**" and filtered here.
func (s *Store) listS3(_ context.Context, prefix string) ([]string, error) {
	root, err := prefixDir(prefix)
	if err != nil {
		return nil, err
	}
	if strings.ContainsAny(prefix, `*?[]{}\`) {
		return nil, fmt.Errorf("prefix %q holds a glob metacharacter the S3 listing cannot match literally", prefix)
	}
	pattern := "**"
	if root != "" {
		pattern = root + "/**"
	}
	return s.readFlat(pattern, prefix)
}

// listFlat lists a flat key space whose ReadDir takes a plain name prefix (GCS).
func (s *Store) listFlat(_ context.Context, prefix string) ([]string, error) {
	if _, err := prefixDir(prefix); err != nil {
		return nil, err
	}
	return s.readFlat(prefix, prefix)
}

// readFlat is the keys under prefix that ReadDir(name) returns; a flat store
// names each entry by its whole key.
func (s *Store) readFlat(name, prefix string) ([]string, error) {
	entries, err := s.filesystem.ReadDir(name)
	if err != nil {
		return nil, err
	}
	var keys []string
	for _, entry := range entries {
		if key := entry.FullPath(); !entry.IsDir() && strings.HasPrefix(key, prefix) {
			keys = append(keys, key)
		}
	}
	return keys, nil
}
