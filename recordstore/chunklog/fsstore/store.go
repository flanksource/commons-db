// Package fsstore is a chunklog.Store over a commons-db fs.FilesystemRW. It
// lives apart from chunklog because the fs package links the cloud clients.
//
// Only a store that can create an object if absent fences two compactors.
// NewS3 and NewGCS can: S3 uploads with If-None-Match: * and GCS with
// ifGenerationMatch=0, both atomic on the service. SFTP, SMB and every other
// filesystem through New return chunklog.ErrConditionalUnsupported from
// PutIfAbsent. A compactor on local or shared disk uses chunklog.DirStore,
// which links a temporary file into place.
//
// Put is as atomic as the filesystem's Write: an S3 or GCS object appears
// whole, but a hierarchical filesystem (SFTP, SMB, local) writes the file in
// place, so a concurrent reader can see it partly written.
package fsstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"slices"
	"strings"

	cloudaws "github.com/flanksource/commons-db/cloud/aws"
	"github.com/flanksource/commons-db/cloud/gcp"
	"github.com/flanksource/commons-db/fs"
	"github.com/flanksource/commons-db/recordstore/chunklog"
)

// Store keeps chunklog objects in a filesystem, under keys used as paths.
type Store struct {
	filesystem fs.FilesystemRW
	list       func(ctx context.Context, prefix string) ([]string, error)
	put        func(ctx context.Context, key string, body io.Reader) error
	// createIfAbsent uploads key only if it does not exist, or is nil for a
	// filesystem that cannot.
	createIfAbsent func(ctx context.Context, key string, body io.Reader) (bool, error)
}

var _ chunklog.Store = (*Store)(nil)

// New is a store over a hierarchical filesystem (local, SFTP, SMB), listed by
// walking its directories.
func New(filesystem fs.FilesystemRW) *Store {
	store := &Store{filesystem: filesystem}
	store.list = store.walk
	store.put = store.write
	return store
}

// NewS3 is a store over an S3 bucket, listed by key prefix.
func NewS3(options fs.S3FSOptions) *Store {
	filesystem := fs.NewS3FS(options)
	store := &Store{filesystem: filesystem}
	store.list = func(ctx context.Context, prefix string) ([]string, error) {
		return listS3(ctx, filesystem.Client, cloudaws.ListObjectsInput{Bucket: filesystem.Bucket, Prefix: prefix})
	}
	// The filesystem's Write also asks for the object's size, a second request.
	store.put = func(ctx context.Context, key string, body io.Reader) error {
		return filesystem.Client.PutObject(ctx, cloudaws.S3ObjectRef{Bucket: filesystem.Bucket, Key: key}, body, cloudaws.PutObjectOptions{})
	}
	store.createIfAbsent = func(ctx context.Context, key string, body io.Reader) (bool, error) {
		err := filesystem.Client.PutObject(ctx, cloudaws.S3ObjectRef{Bucket: filesystem.Bucket, Key: key}, body, cloudaws.PutObjectOptions{IfAbsent: true})
		if cloudaws.IsPreconditionFailed(err) {
			return false, nil
		}
		return err == nil, err
	}
	return store
}

// NewGCS is a store over a GCS bucket, listed by object name prefix.
func NewGCS(ctx context.Context, bucket string, client *gcp.StorageClient) *Store {
	filesystem := fs.NewGCSFS(ctx, bucket, client)
	store := &Store{filesystem: filesystem}
	store.put = store.write
	store.list = func(ctx context.Context, prefix string) ([]string, error) {
		return listGCS(ctx, client, filesystem.Bucket, prefix)
	}
	store.createIfAbsent = func(ctx context.Context, key string, body io.Reader) (bool, error) {
		_, err := client.WriteObject(ctx, gcp.WriteObjectOptions{Bucket: filesystem.Bucket, Name: key, Body: body, IfAbsent: true})
		if gcp.IsPreconditionFailed(err) {
			return false, nil
		}
		return err == nil, err
	}
	return store
}

func validateKey(key string) error {
	if key == "" || strings.HasPrefix(key, "/") || slices.Contains(strings.Split(key, "/"), "..") {
		return fmt.Errorf("fsstore: invalid key %q", key)
	}
	return nil
}

func (s *Store) Put(ctx context.Context, key string, body io.Reader) error {
	if err := validateKey(key); err != nil {
		return err
	}
	if err := s.put(ctx, key, body); err != nil {
		return fmt.Errorf("fsstore: put %s: %w", key, err)
	}
	return nil
}

func (s *Store) write(ctx context.Context, key string, body io.Reader) error {
	_, err := s.filesystem.Write(ctx, key, body)
	return err
}

func (s *Store) PutIfAbsent(ctx context.Context, key string, body io.Reader) (bool, error) {
	if err := validateKey(key); err != nil {
		return false, err
	}
	if s.createIfAbsent == nil {
		return false, fmt.Errorf("fsstore: put %s: %w", key, chunklog.ErrConditionalUnsupported)
	}
	created, err := s.createIfAbsent(ctx, key, body)
	if err != nil {
		return false, fmt.Errorf("fsstore: put %s: %w", key, err)
	}
	return created, nil
}

func (s *Store) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := validateKey(key); err != nil {
		return nil, err
	}
	body, err := s.filesystem.Read(ctx, key)
	if errors.Is(err, iofs.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s: %w", chunklog.ErrNotFound, key, err)
	}
	if err != nil {
		return nil, fmt.Errorf("fsstore: get %s: %w", key, err)
	}
	return body, nil
}

func (s *Store) List(ctx context.Context, prefix string) ([]string, error) {
	keys, err := s.list(ctx, prefix)
	if err != nil {
		return nil, fmt.Errorf("fsstore: list %s: %w", prefix, err)
	}
	slices.Sort(keys)
	return keys, nil
}

func (s *Store) Delete(ctx context.Context, key string) error {
	if err := validateKey(key); err != nil {
		return err
	}
	if err := s.filesystem.Delete(ctx, key); err != nil {
		return fmt.Errorf("fsstore: delete %s: %w", key, err)
	}
	return nil
}
