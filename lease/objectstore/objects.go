package objectstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/gofrs/flock"

	cloudaws "github.com/flanksource/commons-db/cloud/aws"
	"github.com/flanksource/commons-db/cloud/gcp"
)

type s3Objects struct {
	client *cloudaws.S3
	bucket string
}

// S3 keeps leases in a bucket of a service that honours If-Match and
// If-None-Match on PutObject, as S3 and R2 do.
func S3(client *cloudaws.S3, bucket string) Objects { return s3Objects{client: client, bucket: bucket} }

func (o s3Objects) ref(key string) cloudaws.S3ObjectRef {
	return cloudaws.S3ObjectRef{Bucket: o.bucket, Key: key}
}

func (o s3Objects) Get(ctx context.Context, key string) ([]byte, string, error) {
	object, err := o.client.GetObject(ctx, o.ref(key))
	if cloudaws.IsNotFound(err) {
		return nil, "", fmt.Errorf("%w: %w", fs.ErrNotExist, err)
	}
	if err != nil {
		return nil, "", err
	}
	data, err := io.ReadAll(object.Body)
	return data, object.ETag, errors.Join(err, object.Body.Close())
}

func (o s3Objects) Create(ctx context.Context, key string, data []byte) error {
	return o.put(ctx, key, data, cloudaws.PutObjectOptions{IfAbsent: true})
}

func (o s3Objects) Swap(ctx context.Context, key string, data []byte, version string) error {
	return o.put(ctx, key, data, cloudaws.PutObjectOptions{IfMatch: version})
}

func (o s3Objects) put(ctx context.Context, key string, data []byte, options cloudaws.PutObjectOptions) error {
	err := o.client.PutObject(ctx, o.ref(key), bytes.NewReader(data), options)
	// If-Match on an object that is gone answers 404.
	if cloudaws.IsPreconditionFailed(err) || options.IfMatch != "" && cloudaws.IsNotFound(err) {
		return fmt.Errorf("%w: %w", ErrConflict, err)
	}
	return err
}

type gcsObjects struct {
	client *gcp.StorageClient
	bucket string
}

// GCS keeps leases in a Cloud Storage bucket.
func GCS(client *gcp.StorageClient, bucket string) Objects {
	return gcsObjects{client: client, bucket: bucket}
}

// Get reads the generation first: data newer than it cannot be swapped.
func (o gcsObjects) Get(ctx context.Context, key string) ([]byte, string, error) {
	object, err := o.client.GetObject(ctx, o.bucket, key)
	if err == nil {
		var body io.ReadCloser
		if body, err = o.client.OpenObject(ctx, o.bucket, key); err == nil {
			data, readErr := io.ReadAll(body)
			return data, strconv.FormatInt(object.Generation, 10), errors.Join(readErr, body.Close())
		}
	}
	if gcp.IsNotFound(err) {
		return nil, "", fmt.Errorf("%w: %w", fs.ErrNotExist, err)
	}
	return nil, "", err
}

func (o gcsObjects) Create(ctx context.Context, key string, data []byte) error {
	return o.write(ctx, gcp.WriteObjectOptions{Name: key, Body: bytes.NewReader(data), IfAbsent: true})
}

func (o gcsObjects) Swap(ctx context.Context, key string, data []byte, version string) error {
	generation, err := strconv.ParseInt(version, 10, 64)
	if err != nil {
		return fmt.Errorf("version %q is not a generation: %w", version, err)
	}
	return o.write(ctx, gcp.WriteObjectOptions{Name: key, Body: bytes.NewReader(data), IfGeneration: generation})
}

func (o gcsObjects) write(ctx context.Context, options gcp.WriteObjectOptions) error {
	options.Bucket = o.bucket
	_, err := o.client.WriteObject(ctx, options)
	if gcp.IsPreconditionFailed(err) {
		return fmt.Errorf("%w: %w", ErrConflict, err)
	}
	return err
}

type dirObjects struct{ dir string }

// Dir keeps leases in a directory of a local filesystem, for processes of one
// host and for tests. A file lock makes each write atomic.
func Dir(dir string) Objects { return dirObjects{dir: dir} }

func (o dirObjects) path(key string) string { return filepath.Join(o.dir, filepath.FromSlash(key)) }

func (o dirObjects) Get(_ context.Context, key string) ([]byte, string, error) {
	data, err := os.ReadFile(o.path(key))
	if err != nil {
		return nil, "", err
	}
	return data, versionOf(data), nil
}

func versionOf(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (o dirObjects) Create(ctx context.Context, key string, data []byte) error {
	return o.Swap(ctx, key, data, "")
}

// Swap writes key while it is at version, which is "" while it is absent.
func (o dirObjects) Swap(ctx context.Context, key string, data []byte, version string) (err error) {
	target := o.path(key)
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	lock := flock.New(target + ".lock")
	if _, err := lock.TryLockContext(ctx, 5*time.Millisecond); err != nil {
		return errors.Join(err, lock.Close())
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	_, current, err := o.Get(ctx, key)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if current != version {
		return ErrConflict
	}
	// The record can hold a secret, so only its owner reads it.
	if err := os.WriteFile(target+".tmp", data, 0o600); err != nil {
		return err
	}
	return os.Rename(target+".tmp", target)
}
