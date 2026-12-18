//go:build darwin || linux

package sqlite

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

func managedRuntimeDir(dir string) (string, error) {
	if dir == "" {
		dir = fmt.Sprintf("/tmp/commons-db-%d", os.Geteuid())
	}
	if !filepath.IsAbs(dir) {
		return "", errors.New("sqlite: RuntimeDir must be absolute")
	}
	dir = filepath.Clean(dir)
	socket := filepath.Join(dir, strings.Repeat("0", 32)+".sock")
	if limit := len(unix.RawSockaddrUnix{}.Path); len(socket) >= limit || strings.ContainsRune(socket, 0) {
		return "", fmt.Errorf("sqlite: invalid Unix socket path %q, use a private RuntimeDir with a socket path shorter than %d bytes", socket, limit)
	}
	if err := privateDir(dir); err != nil {
		return "", err
	}
	return dir, nil
}

// The adjacent lock already follows filesystem name equivalence, including
// case folding. Its identity is available before the database exists and
// survives a change of writer. The lock file must never be removed while in use.
func managedLockIdentity(path string) (string, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return "", fmt.Errorf("sqlite: open ownership lock: %w", err)
	}
	info, statErr := file.Stat()
	if err := errors.Join(statErr, file.Close()); err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return "", fmt.Errorf("sqlite: expected ordinary ownership lock %s", path)
	}
	return fileIdentity(info), nil
}

func fileIdentity(info os.FileInfo) string {
	stat := info.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%d:%d", stat.Dev, stat.Ino)
}
