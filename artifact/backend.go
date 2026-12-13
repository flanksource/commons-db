package artifact

import (
	"context"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"

	"github.com/flanksource/commons-db/fs"
)

// Backend holds artifacts sized or configured for external storage.
type Backend interface {
	// Read returns ErrBlobNotFound (wrapped or not) for a key it does not hold.
	Read(ctx context.Context, key string) (io.ReadCloser, error)
	Write(ctx context.Context, key string, body io.Reader) error
	// Delete removes key; a missing key is not an error.
	Delete(ctx context.Context, key string) error
}

// FromFilesystem adapts a commons-db filesystem. Only filesystems whose Read
// reports a missing path as fs.ErrNotExist (local, SFTP, SMB) map it to
// ErrBlobNotFound; any other Read error is returned as is.
func FromFilesystem(filesystem fs.FilesystemRW) Backend {
	return filesystemBackend{fs: filesystem}
}

type filesystemBackend struct {
	fs fs.FilesystemRW
}

func (b filesystemBackend) Read(ctx context.Context, key string) (io.ReadCloser, error) {
	rc, err := b.fs.Read(ctx, key)
	if errors.Is(err, iofs.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s: %w", ErrBlobNotFound, key, err)
	}
	return rc, err
}

func (b filesystemBackend) Write(ctx context.Context, key string, body io.Reader) error {
	_, err := b.fs.Write(ctx, key, body)
	return err
}

func (b filesystemBackend) Delete(ctx context.Context, key string) error {
	return b.fs.Delete(ctx, key)
}
