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

	cloudaws "github.com/flanksource/commons-db/cloud/aws"
	"github.com/flanksource/commons-db/cloud/gcp"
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

// listS3 is every key under input's prefix.
func listS3(ctx context.Context, client *cloudaws.S3, input cloudaws.ListObjectsInput) ([]string, error) {
	if _, err := prefixDir(input.Prefix); err != nil {
		return nil, err
	}
	var keys []string
	for {
		page, err := client.ListObjectsV2(ctx, input)
		if err != nil {
			return nil, err
		}
		for _, object := range page.Objects {
			if !strings.HasSuffix(object.Key, "/") {
				keys = append(keys, object.Key)
			}
		}
		if page.NextContinuationToken == "" {
			return keys, nil
		}
		input.ContinuationToken = page.NextContinuationToken
	}
}

// listGCS is every object name under prefix.
func listGCS(ctx context.Context, client *gcp.StorageClient, bucket, prefix string) ([]string, error) {
	if _, err := prefixDir(prefix); err != nil {
		return nil, err
	}
	objects, err := client.ListObjects(ctx, bucket, prefix)
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(objects))
	for _, object := range objects {
		keys = append(keys, object.Name)
	}
	return keys, nil
}
