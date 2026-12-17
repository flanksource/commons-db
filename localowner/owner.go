// Package localowner provides local file election and private control sockets.
package localowner

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"time"

	"github.com/gofrs/flock"
)

func Listen(path string) (*net.UnixListener, error) {
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 && !(info.Mode().IsRegular() && info.Size() == 0) {
			return nil, fmt.Errorf("expected socket at %s", path)
		}
		if conn, dialErr := net.DialTimeout("unix", path, 500*time.Millisecond); dialErr == nil {
			_ = conn.Close()
			return nil, fmt.Errorf("record store owner: control socket %s is already served", path)
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("record store owner: remove stale control socket %s: %w", path, err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("record store owner: inspect control socket %s: %w", path, err)
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("record store owner: listen on control socket %s: %w", path, err)
	}
	listener.SetUnlinkOnClose(false)
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, errors.Join(fmt.Errorf("record store owner: restrict control socket %s: %w", path, err), listener.Close())
	}
	return listener, nil
}

func TryLock(path string) (*flock.Flock, bool, error) {
	lock := flock.New(path)
	held, err := lock.TryLock()
	if err != nil {
		return nil, false, fmt.Errorf("record store owner: lock %s: %w", path, err)
	}
	if !held {
		return nil, false, lock.Close()
	}
	return lock, true, nil
}
